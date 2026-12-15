using System.Diagnostics;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;

namespace CalculatorFrontend;

/// <summary>
/// Sign-in with Microsoft Entra ID (authorization code flow with PKCE) when
/// AUTH_ENABLED=true, as in the Go frontends: the frontend proves its identity
/// with its Workload Identity token (AZURE_FEDERATED_TOKEN_FILE) or, for local
/// tests, AUTH_CLIENT_SECRET, and keeps the access token in the cookie
/// demo_token for AUTH_COOKIE_DOMAIN, so one sign-in covers every host.
/// </summary>
internal static class SignIn
{
    private const string StateCookie = "demo_signin";
    private static readonly HttpClient TokenClient = new() { Timeout = TimeSpan.FromSeconds(15) };

    private static string UserScope => Environment.GetEnvironmentVariable("AUTH_USER_SCOPE") is { Length: > 0 } scope
        ? scope.Trim() : $"api://{Auth.Audience}/access_as_user";
    private static string? CookieDomain => Environment.GetEnvironmentVariable("AUTH_COOKIE_DOMAIN") is { Length: > 0 } domain
        ? domain.Trim() : null;
    private static string EntraUrl(string endpoint) => $"https://login.microsoftonline.com/{Auth.Tenant}/oauth2/v2.0/{endpoint}";

    private static string External(HttpContext context, string path)
    {
        var scheme = context.Request.Headers["X-Forwarded-Proto"].FirstOrDefault() ?? "https";
        return $"{scheme}://{context.Request.Host}{context.Request.PathBase}{path}";
    }

    private static string Random() => Base64Url(RandomNumberGenerator.GetBytes(32));
    private static string Base64Url(byte[] bytes) => Convert.ToBase64String(bytes).TrimEnd('=').Replace('+', '-').Replace('/', '_');

    private sealed record State(string S, string V, string R);

    /// <summary>
    /// Serves /auth/login, /auth/callback, /auth/logout and /auth/me and, when
    /// enabled, lets every other request through only with a valid token
    /// (span "auth.check"); pages go to the sign-in, other requests get 401.
    /// </summary>
    public static void UseSignIn(this WebApplication app, ActivitySource activities)
    {
        app.Use(async (context, next) =>
        {
            var path = context.Request.Path.Value ?? "";
            if (!Auth.Enabled)
            {
                if (path == "/auth/me")
                    context.Response.StatusCode = StatusCodes.Status204NoContent;
                else
                    await next(context);
                return;
            }
            switch (path)
            {
                case "/auth/login": Login(context); return;
                case "/auth/callback": await Callback(context); return;
                case "/auth/logout": Logout(context); return;
                case "/auth/me": await Me(context, activities); return;
            }
            if (context.Request.Path.StartsWithSegments("/health"))
            {
                await next(context);
                return;
            }
            if (await Auth.CheckAsync(context, activities) is null)
            {
                if (HttpMethods.IsGet(context.Request.Method) && context.Request.Headers.Accept.ToString().Contains("text/html"))
                {
                    var back = External(context, context.Request.Path + context.Request.QueryString);
                    context.Response.Redirect($"{context.Request.PathBase}/auth/login?return={Uri.EscapeDataString(back)}");
                    return;
                }
                context.Response.StatusCode = StatusCodes.Status401Unauthorized;
                context.Response.Headers.WWWAuthenticate = "Bearer realm=\"democomp\"";
                return;
            }
            await next(context);
        });
    }

    /// <summary>Keeps the return address on this stage's hosts.</summary>
    private static string AllowedReturn(HttpContext context, string? target)
    {
        if (string.IsNullOrEmpty(target) || !Uri.TryCreate(target, UriKind.Absolute, out var uri))
            return External(context, "/");
        var host = context.Request.Host.Host;
        var domain = CookieDomain;
        return uri.Host == host || (domain is not null && (uri.Host == domain || uri.Host.EndsWith("." + domain)))
            ? uri.ToString() : External(context, "/");
    }

    private static void Login(HttpContext context)
    {
        var state = new State(Random(), Random(), AllowedReturn(context, context.Request.Query["return"]));
        context.Response.Cookies.Append(StateCookie, Base64Url(JsonSerializer.SerializeToUtf8Bytes(state)), new CookieOptions
        {
            Path = context.Request.PathBase + "/auth", MaxAge = TimeSpan.FromMinutes(10),
            HttpOnly = true, Secure = true, SameSite = SameSiteMode.Lax,
        });
        var challenge = Base64Url(SHA256.HashData(Encoding.ASCII.GetBytes(state.V)));
        var query = new Dictionary<string, string?>
        {
            ["client_id"] = Auth.Audience,
            ["response_type"] = "code",
            ["redirect_uri"] = External(context, "/auth/callback"),
            ["response_mode"] = "query",
            ["scope"] = "openid profile offline_access " + UserScope,
            ["state"] = state.S,
            ["code_challenge"] = challenge,
            ["code_challenge_method"] = "S256",
        };
        context.Response.Redirect(Microsoft.AspNetCore.WebUtilities.QueryHelpers.AddQueryString(EntraUrl("authorize"), query));
    }

    private static async Task Callback(HttpContext context)
    {
        State? state = null;
        if (context.Request.Cookies.TryGetValue(StateCookie, out var raw))
        {
            var padded = raw.Replace('-', '+').Replace('_', '/');
            padded += new string('=', (4 - padded.Length % 4) % 4);
            try { state = JsonSerializer.Deserialize<State>(Convert.FromBase64String(padded)); } catch (FormatException) { }
        }
        if (state is null || context.Request.Query["state"] != state.S)
        {
            context.Response.StatusCode = StatusCodes.Status400BadRequest;
            await context.Response.WriteAsync("The sign-in expired or does not match. Please try again.");
            return;
        }
        var form = new Dictionary<string, string>
        {
            ["client_id"] = Auth.Audience,
            ["grant_type"] = "authorization_code",
            ["code"] = context.Request.Query["code"].ToString(),
            ["redirect_uri"] = External(context, "/auth/callback"),
            ["code_verifier"] = state.V,
            ["scope"] = "openid profile offline_access " + UserScope,
        };
        if (Environment.GetEnvironmentVariable("AUTH_CLIENT_SECRET") is { Length: > 0 } secret)
            form["client_secret"] = secret.Trim();
        else if (Environment.GetEnvironmentVariable("AZURE_FEDERATED_TOKEN_FILE") is { Length: > 0 } file)
        {
            form["client_assertion_type"] = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer";
            form["client_assertion"] = (await File.ReadAllTextAsync(file)).Trim();
        }
        else
            throw new InvalidOperationException("Neither AZURE_FEDERATED_TOKEN_FILE (Workload Identity) nor AUTH_CLIENT_SECRET is set");
        using var response = await TokenClient.PostAsync(EntraUrl("token"), new FormUrlEncodedContent(form), context.RequestAborted);
        using var json = await JsonDocument.ParseAsync(await response.Content.ReadAsStreamAsync(context.RequestAborted));
        if (!json.RootElement.TryGetProperty("access_token", out var accessToken))
        {
            context.Response.StatusCode = StatusCodes.Status502BadGateway;
            await context.Response.WriteAsync("Microsoft Entra ID did not issue a token.");
            return;
        }
        var expiresIn = json.RootElement.TryGetProperty("expires_in", out var e) ? e.GetInt32() : 3600;
        context.Response.Cookies.Delete(StateCookie, new CookieOptions { Path = context.Request.PathBase + "/auth" });
        context.Response.Cookies.Append(Auth.Cookie, accessToken.GetString()!, new CookieOptions
        {
            Path = "/", Domain = CookieDomain, MaxAge = TimeSpan.FromSeconds(expiresIn),
            HttpOnly = true, Secure = true, SameSite = SameSiteMode.Lax,
        });
        context.Response.Redirect(state.R);
    }

    private static void Logout(HttpContext context)
    {
        context.Response.Cookies.Delete(Auth.Cookie, new CookieOptions { Path = "/", Domain = CookieDomain, Secure = true });
        var back = Links.Root is { Length: > 0 } root ? root + "/" : External(context, "/");
        context.Response.Redirect(EntraUrl("logout") + "?post_logout_redirect_uri=" + Uri.EscapeDataString(back));
    }

    private static async Task Me(HttpContext context, ActivitySource activities)
    {
        context.Response.Headers.CacheControl = "no-store";
        var user = await Auth.CheckAsync(context, activities);
        if (user is null)
        {
            context.Response.StatusCode = StatusCodes.Status401Unauthorized;
            return;
        }
        await context.Response.WriteAsJsonAsync(new
        {
            id = user.FindFirst("oid")?.Value,
            name = user.FindFirst("name")?.Value,
            username = user.FindFirst("preferred_username")?.Value,
        });
    }
}
