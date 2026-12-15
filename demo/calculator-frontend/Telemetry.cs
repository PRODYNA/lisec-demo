using System.Diagnostics;
using System.Diagnostics.Metrics;
using OpenTelemetry.Logs;
using OpenTelemetry.Metrics;
using OpenTelemetry.Resources;
using OpenTelemetry.Trace;

namespace CalculatorFrontend;

internal static class Telemetry
{
    public const string Name = ServiceInfo.Name;
    public static readonly ActivitySource Activities = new(Name);
    public static readonly Meter Meter = new(Name);
    public static readonly Counter<long> Actions = Meter.CreateCounter<long>("calculator.ui.actions", "{action}");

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
                .AddOtlpExporter())
            .WithMetrics(metrics => metrics
                .AddMeter(Name, "Microsoft.AspNetCore.Hosting", "Microsoft.AspNetCore.Server.Kestrel",
                    "System.Net.Http", "Microsoft.AspNetCore.Components", "Microsoft.AspNetCore.Components.Server.Circuits")
                .AddAspNetCoreInstrumentation()
                .AddHttpClientInstrumentation()
                .AddRuntimeInstrumentation()
                .AddOtlpExporter());
    }
}
