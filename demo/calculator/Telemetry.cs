using System.Diagnostics;
using System.Diagnostics.Metrics;
using Npgsql;
using OpenTelemetry.Logs;
using OpenTelemetry.Metrics;
using OpenTelemetry.Resources;
using OpenTelemetry.Trace;

namespace Calculator;

internal static class Telemetry
{
    public const string Name = ServiceInfo.Name;
    public static readonly ActivitySource Activities = new(Name);
    public static readonly Meter Meter = new(Name);
    public static readonly Counter<long> Calculations = Meter.CreateCounter<long>("calculator.calculations", "{calculation}");
    public static readonly Counter<long> Persistence = Meter.CreateCounter<long>("calculator.persistence.operations", "{operation}");
    public static readonly Counter<long> Produced = Meter.CreateCounter<long>("calculator.calculations.produced", "{message}");
    public static readonly Histogram<double> MessageDuration = Meter.CreateHistogram<double>("messaging.operation.duration", "s");

    public static void Configure(WebApplicationBuilder builder)
    {
        // LOG_FORMAT (json or text, checked by Cli.Run) selects the console format.
        if (Environment.GetEnvironmentVariable("LOG_FORMAT")?.Trim().ToLowerInvariant() == "text")
            builder.Logging.AddSimpleConsole();
        else
            builder.Logging.AddJsonConsole();
        builder.Logging.AddOpenTelemetry(options =>
        {
            options.IncludeFormattedMessage = true;
            options.IncludeScopes = true;
            options.SetResourceBuilder(ResourceBuilder.CreateDefault().AddService(Name, serviceVersion: ServiceInfo.Version));
            options.AddOtlpExporter();
        });
        builder.Services.AddOpenTelemetry()
            .ConfigureResource(resource => resource.AddService(Name, serviceVersion: ServiceInfo.Version))
            .WithTracing(tracing => tracing
                .AddSource(Name, "auth")
                .AddAspNetCoreInstrumentation(options => options.Filter = context => context.Request.Path != "/health")
                .AddHttpClientInstrumentation()
                .AddHotChocolateInstrumentation()
                .AddNpgsql()
                .AddOtlpExporter())
            .WithMetrics(metrics => metrics
                .AddMeter(Name, "Npgsql", "Microsoft.AspNetCore.Hosting", "Microsoft.AspNetCore.Server.Kestrel", "System.Net.Http")
                .AddAspNetCoreInstrumentation()
                .AddHttpClientInstrumentation()
                .AddRuntimeInstrumentation()
                .AddOtlpExporter());
    }
}
