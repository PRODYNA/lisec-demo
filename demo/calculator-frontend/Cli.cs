using System.CommandLine;
using System.Reflection;
using System.Text.Encodings.Web;
using System.Text.Json;

namespace CalculatorFrontend;

internal static class ServiceInfo
{
    /// <summary>Identifies this service in its command line and telemetry.</summary>
    public const string Name = "calculator-frontend";

    /// <summary>
    /// "undefined" unless set when building. A const cannot change after
    /// compilation, so it comes from the assembly's informational version:
    /// <c>dotnet publish -p:InformationalVersion=1.2.3</c>
    /// </summary>
    public static readonly string Version = typeof(ServiceInfo).Assembly
        .GetCustomAttribute<AssemblyInformationalVersionAttribute>()?.InformationalVersion ?? "undefined";
}

/// <summary>
/// A service setting: given on the command line (--topic-name) or through the
/// environment variable derived from its name (TOPIC_NAME).
/// </summary>
internal sealed record Setting(string Name, string Description, string? DefaultValue = null, bool Required = false)
{
    public string EnvName => Name.ToUpperInvariant().Replace('-', '_');
}

internal static class Cli
{
    /// <summary>
    /// Runs the "service" and "version" commands. "service" resolves every
    /// setting (command line, then environment, then default), writes it to the
    /// environment the service reads and starts the service.
    /// </summary>
    public static async Task<int> Run(string[] args, string description, IReadOnlyList<Setting> settings, Func<Task> serve)
    {
        settings = [.. settings, new("log-format", "Log format on stdout: json or text", "json")];
        var options = settings.Select(setting => (setting, option: new Option<string?>("--" + setting.Name)
        {
            Description = setting.Description
                + (setting.DefaultValue is null ? "" : $" (default: \"{setting.DefaultValue}\")")
                + (setting.Required ? " (required)" : "")
                + $" [${setting.EnvName}]",
        })).ToList();
        var service = new Command("service", "start the service");
        foreach (var (_, option) in options)
            service.Options.Add(option);
        service.SetAction(async parseResult =>
        {
            foreach (var (setting, option) in options)
            {
                var value = parseResult.GetValue(option) is { Length: > 0 } given ? given
                    : Environment.GetEnvironmentVariable(setting.EnvName) is { Length: > 0 } env ? env
                    : setting.DefaultValue;
                if (string.IsNullOrEmpty(value))
                {
                    if (!setting.Required)
                        continue;
                    LogError($"Required option \"{setting.Name}\" not set (--{setting.Name} or ${setting.EnvName})");
                    return 1;
                }
                Environment.SetEnvironmentVariable(setting.EnvName, value);
            }
            if (Environment.GetEnvironmentVariable("LOG_FORMAT")?.Trim().ToLowerInvariant() is not ("json" or "text"))
            {
                LogError($"LOG_FORMAT must be json or text, not \"{Environment.GetEnvironmentVariable("LOG_FORMAT")}\"");
                return 1;
            }
            try
            {
                await serve();
                return 0;
            }
            catch (Exception ex)
            {
                // Exit non-zero, so the container is restarted.
                LogError($"service failed: {ex}");
                return 1;
            }
        });
        var version = new Command("version", "print the version");
        version.SetAction(parseResult => parseResult.InvocationConfiguration.Output.WriteLine(ServiceInfo.Version));
        var root = new RootCommand(description) { service, version };
        var parseResult = root.Parse(args);
        if (parseResult.Errors.Count > 0)
        {
            foreach (var error in parseResult.Errors)
                LogError(error.Message);
            return 1;
        }
        // The web host shuts down gracefully on SIGTERM itself; do not let the
        // parser cut that short.
        return await parseResult.InvokeAsync(new InvocationConfiguration { ProcessTerminationTimeout = null });
    }

    /// <summary>
    /// Logs an error of the command line itself, before or around the web
    /// host, in the shape of the .NET console formatter LOG_FORMAT selects.
    /// </summary>
    // Escapes like the .NET JSON console formatter: quotes stay readable.
    private static readonly JsonSerializerOptions JsonOptions = new() { Encoder = JavaScriptEncoder.UnsafeRelaxedJsonEscaping };

    private static void LogError(string message)
    {
        const string category = "CalculatorFrontend.Cli";
        if (Environment.GetEnvironmentVariable("LOG_FORMAT")?.Trim().ToLowerInvariant() == "text")
        {
            Console.Out.WriteLine($"fail: {category}[0]\n      {message.Replace("\n", "\n      ")}");
            return;
        }
        Console.Out.WriteLine(JsonSerializer.Serialize(new
        {
            Timestamp = DateTimeOffset.UtcNow.ToString("O"),
            EventId = 0,
            LogLevel = "Error",
            Category = category,
            Message = message,
        }, JsonOptions));
    }
}
