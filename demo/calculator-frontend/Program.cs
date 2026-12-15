using CalculatorFrontend;
using CalculatorFrontend.Components;
using Microsoft.AspNetCore.DataProtection;
using Microsoft.AspNetCore.HttpOverrides;
using StackExchange.Redis;

return await Cli.Run(args, "Calculator web frontend",
[
    new("http-port", "TCP port the HTTP server listens on", "8080"),
    new("main-path", "URL path prefix the service is served under", "/calculator"),
    new("public-url-pattern", "Public URL of every service with {service} for its name, e.g. https://{service}.demo.example.com; empty: /<service> on this host"),
    new("public-root-url", "Public URL of the landing page, e.g. https://demo.example.com; empty: this host"),
    new("calculator-api-url", "URL of the calculator GraphQL API", "http://calculator:8080/calculator/api/graphql"),
    new("valkey-address", "Valkey address (host:port) for the shared Data Protection keys"),
    .. Auth.Settings,
], Serve);

// Starts the service with the settings Cli.Run resolved into the environment.
static async Task Serve()
{
    var builder = WebApplication.CreateBuilder();
    Auth.CheckSettings();
    builder.Services.AddApiAuthentication();
    // On SIGTERM: finish requests and the event in flight within the container's 25 s
    // termination grace period (after its 5 s preStop pause).
    builder.Services.Configure<HostOptions>(options => options.ShutdownTimeout = TimeSpan.FromSeconds(15));
    Telemetry.Configure(builder);
    builder.WebHost.UseUrls($"http://0.0.0.0:{Environment.GetEnvironmentVariable("HTTP_PORT") ?? "8080"}");
    builder.Services.AddRazorComponents().AddInteractiveServerComponents();
    // Replicas share the Data Protection key ring (antiforgery tokens and Blazor
    // circuit descriptors) through Valkey, so a circuit can start on any replica.
    var dataProtection = builder.Services.AddDataProtection().SetApplicationName(ServiceInfo.Name);
    if (Environment.GetEnvironmentVariable("VALKEY_ADDRESS") is { Length: > 0 } valkey)
    {
        dataProtection.PersistKeysToStackExchangeRedis(
            ConnectionMultiplexer.Connect($"{valkey},abortConnect=false"), $"{ServiceInfo.Name}:data-protection-keys");
    }
    builder.Services.AddHttpClient<CalculatorClient>(client =>
    {
        client.BaseAddress = new Uri(Environment.GetEnvironmentVariable("CALCULATOR_API_URL") ??
            "http://calculator:8080/calculator/api/graphql");
        client.Timeout = TimeSpan.FromSeconds(10);
    })
        .AddHttpMessageHandler<Auth.ForwardTokenHandler>();
    // Traefik terminates HTTPS and forwards plain HTTP. Take the scheme and the
    // client address from its X-Forwarded headers, so absolute URLs (the page's
    // <base href>, hence blazor.web.js and auth/me) use https; otherwise the
    // browser blocks them as mixed content and the calculator never renders.
    // Traefik's address is not known in advance, so any sender is trusted; a
    // forged header changes only the scheme of the page's URLs and the logged
    // client address.
    builder.Services.Configure<ForwardedHeadersOptions>(options =>
    {
        options.ForwardedHeaders = ForwardedHeaders.XForwardedFor | ForwardedHeaders.XForwardedProto;
        options.KnownIPNetworks.Clear();
        options.KnownProxies.Clear();
    });
    var app = builder.Build();
    app.UseForwardedHeaders();
    var path = (Environment.GetEnvironmentVariable("MAIN_PATH") ?? "/calculator").TrimEnd('/');
    app.UsePathBase(path);
    app.UseRouting();
    app.Use(async (context, next) =>
    {
        context.Response.Headers.CacheControl = "no-store";
        await next(context);
    });
    app.UseSignIn(Telemetry.Activities);
    app.UseAntiforgery();
    app.MapGet("/health", () => Results.Ok());
    app.MapStaticAssets();
    app.MapRazorComponents<App>().AddInteractiveServerRenderMode();
    await app.RunAsync();
}
