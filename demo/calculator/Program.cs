using Calculator;
using HotChocolate.Types;
using HotChocolate.Diagnostics;
using Npgsql;

return await Cli.Run(args, "Calculator GraphQL service",
[
    new("http-port", "TCP port the HTTP server listens on", "8080"),
    new("main-path", "URL path prefix the service is served under", "/calculator/api"),
    new("database-url", "PostgreSQL connection string",
        "Host=localhost;Database=calculator;Username=democomp;Password=democomp;Search Path=calculator"),
    new("database-auth", "PostgreSQL authentication: password (from database-url) or azure (Microsoft Entra token of the managed identity)", "password"),
    new("product-api-url", "URL of the product GraphQL API", "http://product:8080/product/api/graphql"),
    new("pricing-api-url", "URL of the pricing GraphQL API", "http://pricing:8080/pricing/api/graphql"),
    new("servicebus-connection-string", "Azure Service Bus connection string (emulator or SAS key); takes precedence over servicebus-namespace"),
    new("servicebus-namespace", "Service Bus namespace host name (e.g. sb-democomp-dev.servicebus.windows.net), reached with the managed identity"),
    new("servicebus-publish-topic", "Service Bus topic calculations are published to", Required: true),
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
    var path = (Environment.GetEnvironmentVariable("MAIN_PATH") ?? "/calculator/api").TrimEnd('/');
    builder.WebHost.UseUrls($"http://0.0.0.0:{Environment.GetEnvironmentVariable("HTTP_PORT") ?? "8080"}");
    builder.Services.AddHttpClient<Catalog>(client => client.Timeout = TimeSpan.FromSeconds(10))
        .AddHttpMessageHandler<Auth.ForwardTokenHandler>();
    builder.Services.AddDataProtection();
    builder.Services.AddSingleton(_ => Database.CreateDataSource(
        Environment.GetEnvironmentVariable("DATABASE_URL") ??
        "Host=localhost;Database=calculator;Username=democomp;Password=democomp;Search Path=calculator",
        Environment.GetEnvironmentVariable("DATABASE_AUTH")));
    builder.Services.AddSingleton<CalculationStore>();
    builder.Services.AddHostedService<CalculationPublisher>();
    builder.Services.AddGraphQLServer()
        .AddInstrumentation(options => options.Scopes = ActivityScopes.All)
        .DisableIntrospection(false)
        .AddDocumentFromFile(System.IO.Path.Combine(builder.Environment.ContentRootPath, "schema.graphqls"))
        .AddType<DecimalType>()
        .AddType<DateTimeType>()
        .BindRuntimeType<CatalogProduct>("Product")
        .BindRuntimeType<CalculationItem>("CalculationItemInput")
        .BindRuntimeType<CalculationLine>("CalculationLine")
        .BindRuntimeType<Calculation>("Calculation")
        .BindRuntimeType<SavedCalculation>("SavedCalculation")
        .AddResolver("Query", "savedCalculations", async context =>
            await context.Service<CalculationStore>().List(context.RequestAborted))
        .AddResolver("Mutation", "saveCalculation", async context =>
            await context.Service<CalculationStore>().Save(context.ArgumentValue<string>("snapshot"), context.RequestAborted))
        .AddResolver("Mutation", "deleteCalculation", async context =>
            await context.Service<CalculationStore>().Delete(context.ArgumentValue<string>("id"), context.RequestAborted))
        .AddResolver("Query", "products", async context =>
            await context.Service<Catalog>().Load(context.RequestAborted))
        .AddResolver("Query", "calculate", async context =>
            await context.Service<Catalog>().Calculate(
                context.ArgumentValue<CalculationItem[]>("items"), context.RequestAborted));
    var app = builder.Build();
    // Fail at once if the database or Service Bus cannot be used; Cli.Run
    // exits non-zero and is restarted until they can.
    using (var startup = new CancellationTokenSource(TimeSpan.FromSeconds(30)))
    {
        await app.Services.GetRequiredService<CalculationStore>().Initialize(startup.Token);
        await CalculationPublisher.Check(startup.Token);
    }
    app.UseRequireAuth(Telemetry.Activities);
    app.MapGet("/health", () => Results.Ok());
    app.MapGraphQL(path + "/graphql");
    await app.RunAsync();
}
