using System.Diagnostics;
using System.Text.Json;
using Azure.Identity;
using Azure.Messaging.ServiceBus;
using Npgsql;
using OpenTelemetry;

namespace Calculator;

public sealed class CalculationPublisher(NpgsqlDataSource database, ILogger<CalculationPublisher> logger) : BackgroundService
{
    /// <summary>
    /// Connects with SERVICEBUS_CONNECTION_STRING (the emulator or a SAS key)
    /// when it is set, and otherwise to SERVICEBUS_NAMESPACE with
    /// DefaultAzureCredential: the workload's managed identity through Azure
    /// Workload Identity, or az login locally.
    /// </summary>
    private static ServiceBusClient CreateClient()
    {
        if (Environment.GetEnvironmentVariable("SERVICEBUS_CONNECTION_STRING") is { Length: > 0 } connectionString)
            return new ServiceBusClient(connectionString);
        var ns = (Environment.GetEnvironmentVariable("SERVICEBUS_NAMESPACE") ?? "").Trim();
        if (ns.StartsWith("sb://", StringComparison.OrdinalIgnoreCase))
            ns = ns["sb://".Length..];
        ns = ns.TrimEnd('/');
        if (ns.Length == 0)
            throw new InvalidOperationException("SERVICEBUS_CONNECTION_STRING or SERVICEBUS_NAMESPACE is required");
        return new ServiceBusClient(ns, new DefaultAzureCredential());
    }

    private static string Topic()
    {
        var topic = Environment.GetEnvironmentVariable("SERVICEBUS_PUBLISH_TOPIC");
        if (string.IsNullOrWhiteSpace(topic))
            throw new InvalidOperationException("SERVICEBUS_PUBLISH_TOPIC is required");
        return topic.Trim();
    }

    /// <summary>
    /// Fails unless the topic can be sent to: opening the sender link checks
    /// the namespace, the identity's right to send and that the topic exists,
    /// without sending a message.
    /// </summary>
    public static async Task Check(CancellationToken cancellationToken)
    {
        var topic = Topic();
        await using var client = CreateClient();
        await using var sender = client.CreateSender(topic);
        try
        {
            using var batch = await sender.CreateMessageBatchAsync(cancellationToken);
        }
        catch (Exception ex)
        {
            throw new InvalidOperationException($"Service Bus unavailable: cannot send to topic {topic}", ex);
        }
    }

    protected override async Task ExecuteAsync(CancellationToken stoppingToken)
    {
        var topic = Topic();
        await using var client = CreateClient();
        await using var sender = client.CreateSender(topic);
        while (!stoppingToken.IsCancellationRequested)
        {
            try
            {
                while (!stoppingToken.IsCancellationRequested)
                {
                    // An event in flight is sent and removed from the outbox even
                    // when shutdown starts, instead of being sent again after the
                    // restart; the loop stops before the next one.
                    using var inFlight = new CancellationTokenSource(TimeSpan.FromSeconds(15));
                    if (!await Publish(sender, inFlight.Token))
                        await Task.Delay(TimeSpan.FromSeconds(1), stoppingToken);
                }
            }
            catch (OperationCanceledException) when (stoppingToken.IsCancellationRequested) { break; }
            catch (Exception ex) when (ex is ServiceBusException or NpgsqlException or JsonException or TimeoutException)
            {
                logger.LogError(ex, "Publish calculation outbox failed; retrying");
            }
            try { await Task.Delay(TimeSpan.FromSeconds(1), stoppingToken); }
            catch (OperationCanceledException) when (stoppingToken.IsCancellationRequested) { break; }
        }
    }

    private async Task<bool> Publish(ServiceBusSender sender, CancellationToken token)
    {
        using var pollingSuppression = SuppressInstrumentationScope.Begin();
        await using var connection = await database.OpenConnectionAsync(token);
        await using var transaction = await connection.BeginTransactionAsync(token);
        await using (var advisory = new NpgsqlCommand("SELECT pg_advisory_xact_lock(726912846310)", connection, transaction))
            await advisory.ExecuteNonQueryAsync(token);
        Guid eventId, calculationId;
        DateTime created;
        Dictionary<string, string> carrier;
        await using (var command = new NpgsqlCommand("""
            SELECT id,calculation_id,trace_context,created
            FROM calculator.event_outbox ORDER BY sequence LIMIT 1 FOR UPDATE
            """, connection, transaction))
        await using (var reader = await command.ExecuteReaderAsync(token))
        {
            if (!await reader.ReadAsync(token))
            {
                await reader.DisposeAsync();
                await transaction.CommitAsync(token);
                return false;
            }
            eventId = reader.GetGuid(0);
            calculationId = reader.GetGuid(1);
            carrier = JsonSerializer.Deserialize<Dictionary<string, string>>(reader.GetString(2))
                ?? throw new JsonException("Missing outbox trace context.");
            created = reader.GetDateTime(3);
        }
        // Restore instrumentation before continuing the saved calculation trace.
        pollingSuppression.Dispose();
        ActivityContext.TryParse(carrier.GetValueOrDefault("traceparent"),
            carrier.GetValueOrDefault("tracestate"), isRemote: true, out var parent);
        using var activity = Telemetry.Activities.StartActivity(sender.EntityPath + " publish", ActivityKind.Producer, parent);
        activity?.SetTag("messaging.system", "servicebus");
        activity?.SetTag("messaging.destination.name", sender.EntityPath);
        var envelope = new Dictionary<string, object>
        {
            ["specversion"] = "1.0",
            ["id"] = eventId.ToString(),
            ["source"] = "urn:democomp:calculator",
            ["type"] = "com.democomp.calculation.created.v1",
            ["subject"] = "calculation/" + calculationId,
            ["time"] = created.ToUniversalTime().ToString("O"),
            ["datacontenttype"] = "application/json",
            ["data"] = new { id = calculationId.ToString() }
        };
        var properties = new Dictionary<string, object>();
        if (activity is not null)
        {
            properties["traceparent"] = activity.Id!;
            envelope["traceparent"] = activity.Id!;
            if (!string.IsNullOrEmpty(activity.TraceStateString))
            {
                properties["tracestate"] = activity.TraceStateString;
                envelope["tracestate"] = activity.TraceStateString;
            }
        }
        // The CloudEvent ID doubles as MessageId so topic duplicate detection
        // drops retries of an outbox row that was sent but not yet deleted.
        var message = new ServiceBusMessage(JsonSerializer.SerializeToUtf8Bytes(envelope))
        {
            MessageId = eventId.ToString(),
            ContentType = "application/cloudevents+json",
            Subject = "calculation/" + calculationId
        };
        foreach (var (key, value) in properties)
            message.ApplicationProperties[key] = value;
        var started = Stopwatch.GetTimestamp();
        try
        {
            await sender.SendMessageAsync(message, token);
            await using var delete = new NpgsqlCommand("DELETE FROM calculator.event_outbox WHERE id=$1", connection, transaction);
            delete.Parameters.AddWithValue(eventId);
            await delete.ExecuteNonQueryAsync(token);
            await transaction.CommitAsync(token);
            Telemetry.Produced.Add(1);
            logger.LogInformation("Message sent to {Topic}: event {EventId}, calculation {CalculationId}", sender.EntityPath, eventId, calculationId);
            return true;
        }
        catch (Exception ex) when (ex is ServiceBusException or NpgsqlException or TimeoutException)
        {
            activity?.SetStatus(ActivityStatusCode.Error, "Publish failed");
            logger.LogError(ex, "Calculation message publish failed");
            throw;
        }
        finally
        {
            Telemetry.MessageDuration.Record(Stopwatch.GetElapsedTime(started).TotalSeconds,
                new KeyValuePair<string, object?>("messaging.system", "servicebus"),
                new KeyValuePair<string, object?>("messaging.destination.name", sender.EntityPath),
                new KeyValuePair<string, object?>("messaging.operation.name", "publish"));
        }
    }
}
