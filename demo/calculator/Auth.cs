using System.Diagnostics;
using Azure.Core;
using Azure.Identity;
using Microsoft.AspNetCore.Authentication;
using Microsoft.AspNetCore.Authentication.JwtBearer;

namespace Calculator;

/// <summary>
/// Optional authentication with Microsoft Entra ID (AUTH_ENABLED=true), as in
/// the Go services: the API checks every request's JWT, each check in its own
/// span "auth.check"; outgoing calls carry the caller's token, or one of the
/// service's managed identity (span "auth.token") when no user started them.
/// </summary>
internal static class Auth
{
    /// <summary>Holds the user's access token after sign-in, for all hosts of the stage.</summary>
    public const string Cookie = "demo_token";
    private const string TokenItem = "auth.token";

    public static bool Enabled => string.Equals(Environment.GetEnvironmentVariable("AUTH_ENABLED")?.Trim(), "true", StringComparison.OrdinalIgnoreCase);
    private static string Tenant => (Environment.GetEnvironmentVariable("AUTH_TENANT_ID") ?? "").Trim();
    private static string Audience => (Environment.GetEnvironmentVariable("AUTH_AUDIENCE") ?? "").Trim();
    private static string Scope => Environment.GetEnvironmentVariable("AUTH_SCOPE") is { Length: > 0 } scope ? scope.Trim() : Audience + "/.default";
    private static HashSet<string> AllowedClients => [.. (Environment.GetEnvironmentVariable("AUTH_ALLOWED_CLIENTS") ?? "")
        .Split(",", StringSplitOptions.RemoveEmptyEntries | StringSplitOptions.TrimEntries)];

    public static IReadOnlyList<Setting> Settings =>
    [
        new("auth-enabled", "Require and forward Microsoft Entra ID tokens: true or false", "false"),
        new("auth-tenant-id", "Microsoft Entra tenant ID (with auth-enabled)"),
        new("auth-audience", "Client ID of the API app registration the tokens are issued for (with auth-enabled)"),
        new("auth-scope", "Scope of the service's own token for calls without a user (default: <auth-audience>/.default)"),
        new("auth-allowed-clients", "Comma-separated client IDs whose app tokens the API accepts; empty: any client of the tenant"),
    ];

    /// <summary>Fails at startup when authentication is enabled without tenant and audience.</summary>
    public static void CheckSettings()
    {
        if (Enabled && (Tenant.Length == 0 || Audience.Length == 0))
            throw new InvalidOperationException("AUTH_ENABLED=true needs AUTH_TENANT_ID and AUTH_AUDIENCE");
    }

    private static (string? Token, string Source) RequestToken(HttpContext context)
    {
        var header = context.Request.Headers.Authorization.ToString();
        if (header.StartsWith("Bearer ", StringComparison.OrdinalIgnoreCase) && header.Length > 7)
            return (header[7..].Trim(), "header");
        if (context.Request.Cookies.TryGetValue(Cookie, out var cookie) && cookie.Length > 0)
            return (cookie, "cookie");
        return (null, "none");
    }

    /// <summary>Registers JWT validation for Microsoft Entra v2 tokens when enabled.</summary>
    public static void AddApiAuthentication(this IServiceCollection services)
    {
        services.AddHttpContextAccessor();
        services.AddTransient<ForwardTokenHandler>();
        if (!Enabled)
            return;
        services.AddAuthentication(JwtBearerDefaults.AuthenticationScheme).AddJwtBearer(options =>
        {
            options.Authority = $"https://login.microsoftonline.com/{Tenant}/v2.0";
            options.Audience = Audience;
            options.MapInboundClaims = false;
            options.Events = new JwtBearerEvents
            {
                OnMessageReceived = context =>
                {
                    context.Token = RequestToken(context.HttpContext).Token;
                    return Task.CompletedTask;
                },
            };
        });
    }

    /// <summary>
    /// Lets requests through only with a valid token when enabled (health stays
    /// open); each check is the span "auth.check".
    /// </summary>
    public static void UseRequireAuth(this IApplicationBuilder app, ActivitySource activities)
    {
        if (!Enabled)
            return;
        app.Use(async (context, next) =>
        {
            if (context.Request.Path.StartsWithSegments("/health"))
            {
                await next(context);
                return;
            }
            var (token, source) = RequestToken(context);
            using var activity = activities.StartActivity("auth.check");
            activity?.SetTag("auth.provider", "microsoft-entra-id");
            activity?.SetTag("auth.token.source", source);
            activity?.SetTag("http.request.method", context.Request.Method);
            activity?.SetTag("url.path", context.Request.Path.Value);
            async Task Reject(string result, string reason)
            {
                activity?.SetTag("auth.result", result);
                activity?.SetTag("auth.reason", reason);
                activity?.SetStatus(ActivityStatusCode.Error, reason);
                context.Response.StatusCode = StatusCodes.Status401Unauthorized;
                context.Response.Headers.WWWAuthenticate = "Bearer realm=\"democomp\"";
                await context.Response.WriteAsync("Authentication required.");
            }
            if (token is null)
            {
                await Reject("missing", "no bearer token or sign-in cookie");
                return;
            }
            var result = await context.AuthenticateAsync(JwtBearerDefaults.AuthenticationScheme);
            if (!result.Succeeded || result.Principal is null)
            {
                await Reject("rejected", result.Failure?.Message ?? "invalid token");
                return;
            }
            var principal = result.Principal;
            var scopes = principal.FindFirst("scp")?.Value;
            var clientId = principal.FindFirst("azp")?.Value ?? "";
            var kind = string.IsNullOrEmpty(scopes) ? "app" : "user";
            activity?.SetTag("auth.token.kind", kind);
            activity?.SetTag("auth.client_id", clientId);
            activity?.SetTag("enduser.id", principal.FindFirst("oid")?.Value);
            if (scopes is not null)
                activity?.SetTag("enduser.scope", scopes);
            var allowed = AllowedClients;
            if (kind == "app" && allowed.Count > 0 && !allowed.Contains(clientId))
            {
                await Reject("rejected", $"client {clientId} is not in AUTH_ALLOWED_CLIENTS");
                return;
            }
            activity?.SetTag("auth.result", "accepted");
            activity?.Dispose();
            context.User = principal;
            context.Items[TokenItem] = token;
            await next(context);
        });
    }

    private static readonly Lazy<DefaultAzureCredential> Credential = new(() => new DefaultAzureCredential());

    /// <summary>
    /// Adds "Authorization: Bearer" to outgoing calls: the caller's token, else
    /// one of the service's managed identity (span "auth.token").
    /// </summary>
    public sealed class ForwardTokenHandler(IHttpContextAccessor accessor) : DelegatingHandler
    {
        private static readonly ActivitySource TokenActivities = new("auth");

        protected override async Task<HttpResponseMessage> SendAsync(HttpRequestMessage request, CancellationToken cancellationToken)
        {
            if (Enabled && request.Headers.Authorization is null)
            {
                var context = accessor.HttpContext;
                var token = context?.Items[TokenItem] as string ?? (context is null ? null : RequestToken(context).Token);
                if (token is null)
                {
                    using var activity = TokenActivities.StartActivity("auth.token");
                    activity?.SetTag("auth.provider", "microsoft-entra-id");
                    activity?.SetTag("auth.token.kind", "app");
                    activity?.SetTag("auth.scope", Scope);
                    try
                    {
                        token = (await Credential.Value.GetTokenAsync(new TokenRequestContext([Scope]), cancellationToken)).Token;
                    }
                    catch (Exception ex)
                    {
                        activity?.SetStatus(ActivityStatusCode.Error, ex.Message);
                        throw;
                    }
                }
                request.Headers.Authorization = new("Bearer", token);
            }
            return await base.SendAsync(request, cancellationToken);
        }
    }
}
