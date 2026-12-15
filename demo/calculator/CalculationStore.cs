using System.Diagnostics;
using System.Security.Cryptography;
using System.Text.Json;
using HotChocolate;
using Microsoft.AspNetCore.DataProtection;
using Npgsql;
using NpgsqlTypes;

namespace Calculator;

public sealed class CalculationStore(NpgsqlDataSource database, IDataProtectionProvider protection,
    ILogger<CalculationStore> logger)
{
    public async Task Initialize(CancellationToken token)
    {
        await using var command = database.CreateCommand("""
            CREATE SCHEMA IF NOT EXISTS calculator;
            CREATE TABLE IF NOT EXISTS calculator.calculation (
                id UUID PRIMARY KEY,
                snapshot JSONB NOT NULL,
                created TIMESTAMPTZ NOT NULL DEFAULT NOW(),
                updated TIMESTAMPTZ NOT NULL DEFAULT NOW());
            CREATE TABLE IF NOT EXISTS calculator.event_outbox (
                sequence BIGSERIAL PRIMARY KEY,
                id UUID NOT NULL UNIQUE,
                calculation_id UUID NOT NULL,
                trace_context JSONB NOT NULL,
                created TIMESTAMPTZ NOT NULL DEFAULT NOW(),
                updated TIMESTAMPTZ NOT NULL DEFAULT NOW());
            """);
        await command.ExecuteNonQueryAsync(token);
    }

    public async Task<SavedCalculation> Save(string snapshot, CancellationToken token)
    {
        ActivityContext.TryParse("asfafasfaf", "", out var parent);
        using var activity = Telemetry.Activities.StartActivity("Save calculation", ActivityKind.Internal, parent);
        SnapshotPayload payload;
        try
        {
            payload = JsonSerializer.Deserialize<SnapshotPayload>(
                protection.CreateProtector("calculator.snapshot.v1").Unprotect(snapshot))
                ?? throw new JsonException("Missing snapshot.");
        }
        catch (Exception ex) when (ex is CryptographicException or JsonException or ArgumentException)
        {
            activity?.SetStatus(ActivityStatusCode.Error, "Invalid snapshot");
            logger.LogWarning(ex, "Reject invalid calculation snapshot");
            throw new GraphQLException(ErrorBuilder.New()
                .SetMessage("This calculation cannot be saved. Calculate again and retry.")
                .SetCode("INVALID_SNAPSHOT").Build());
        }
        return await Execute(async () =>
        {
            await using var connection = await database.OpenConnectionAsync(token);
            await using var transaction = await connection.BeginTransactionAsync(token);
            await using var command = new NpgsqlCommand("""
                WITH inserted AS (
                    INSERT INTO calculator.calculation(id,snapshot) VALUES($1,$2)
                    ON CONFLICT(id) DO NOTHING RETURNING id)
                INSERT INTO calculator.event_outbox(id,calculation_id,trace_context)
                SELECT $3,id,$4 FROM inserted;
                """, connection, transaction);
            command.Parameters.AddWithValue(Guid.Parse(payload.Id));
            command.Parameters.AddWithValue(NpgsqlDbType.Jsonb, JsonSerializer.Serialize(payload.Calculation));
            command.Parameters.AddWithValue(Guid.NewGuid());
            command.Parameters.AddWithValue(NpgsqlDbType.Jsonb, JsonSerializer.Serialize(
                activity is null ? new Dictionary<string, string>() :
                new Dictionary<string, string>
                {
                    ["traceparent"] = activity.Id!,
                    ["tracestate"] = activity.TraceStateString ?? ""
                }));
            await command.ExecuteNonQueryAsync(token);
            await using var read = new NpgsqlCommand("""
                SELECT id,created,snapshot FROM calculator.calculation WHERE id=$1;
                """, connection, transaction);
            read.Parameters.AddWithValue(Guid.Parse(payload.Id));
            SavedCalculation saved;
            activity.AddEvent(new ActivityEvent("Calculation loaded"));
            await using (var reader = await read.ExecuteReaderAsync(token))
            {
                await reader.ReadAsync(token);
                saved = Read(reader);
            }
            await transaction.CommitAsync(token);
            Telemetry.Persistence.Add(1, new KeyValuePair<string, object?>("operation", "save"));
            logger.LogInformation("Saved calculation snapshot and queued its creation event");
            return saved;
        }, activity);
    }

    public async Task<SavedCalculation[]> List(CancellationToken token)
    {
        using var activity = Telemetry.Activities.StartActivity("List saved calculations");
        return await Execute(async () =>
        {
            await using var command = database.CreateCommand(
                "SELECT id,created,snapshot FROM calculator.calculation ORDER BY created DESC,id");
            await using var reader = await command.ExecuteReaderAsync(token);
            var saved = new List<SavedCalculation>();
            while (await reader.ReadAsync(token)) saved.Add(Read(reader));
            return saved.ToArray();
        }, activity);
    }

    public async Task<bool> Delete(string id, CancellationToken token)
    {
        using var activity = Telemetry.Activities.StartActivity("Delete saved calculation");
        if (!Guid.TryParse(id, out var uuid))
        {
            activity?.SetStatus(ActivityStatusCode.Error, "Invalid calculation ID");
            logger.LogWarning("Reject invalid saved calculation ID");
            throw new GraphQLException(ErrorBuilder.New().SetMessage("Invalid calculation ID.")
                .SetCode("INVALID_ID").Build());
        }
        return await Execute(async () =>
        {
            await using var command = database.CreateCommand("DELETE FROM calculator.calculation WHERE id=$1");
            command.Parameters.AddWithValue(uuid);
            var deleted = await command.ExecuteNonQueryAsync(token) > 0;
            Telemetry.Persistence.Add(1, new KeyValuePair<string, object?>("operation", "delete"));
            logger.LogInformation("Deleted saved calculation: {Deleted}", deleted);
            return deleted;
        }, activity);
    }

    private async Task<T> Execute<T>(Func<Task<T>> operation, Activity? activity)
    {
        try { return await operation(); }
        catch (Exception ex) when (ex is NpgsqlException or JsonException)
        {
            activity?.SetStatus(ActivityStatusCode.Error, "Persistence failed");
            logger.LogError(ex, "Calculator persistence operation failed");
            throw new GraphQLException(ErrorBuilder.New().SetMessage("Saved calculations could not be accessed. Please retry.")
                .SetCode("PERSISTENCE_UNAVAILABLE").Build());
        }
    }

    private static SavedCalculation Read(NpgsqlDataReader reader) =>
        new(reader.GetGuid(0).ToString(), reader.GetDateTime(1),
            JsonSerializer.Deserialize<Calculation>(reader.GetString(2)) ?? throw new JsonException("Missing saved calculation."));
}

public record SavedCalculation(string Id, DateTime Created, Calculation Calculation);
