namespace CalculatorFrontend;

/// <summary>
/// Where browsers reach the other services, as in the Go frontends:
/// PUBLIC_URL_&lt;SERVICE&gt;, else PUBLIC_URL_PATTERN with {service} replaced
/// (e.g. https://{service}.demo.example.com), else /&lt;service&gt; on this
/// host. Root is PUBLIC_ROOT_URL, else this host.
/// </summary>
public static class Links
{
    public static string Service(string service)
    {
        var key = "PUBLIC_URL_" + service.ToUpperInvariant().Replace('-', '_');
        if (Environment.GetEnvironmentVariable(key) is { Length: > 0 } url)
            return url.Trim().TrimEnd('/');
        if (Environment.GetEnvironmentVariable("PUBLIC_URL_PATTERN") is { Length: > 0 } pattern)
            return pattern.Trim().Replace("{service}", service).TrimEnd('/');
        return "/" + service;
    }

    public static string Root => (Environment.GetEnvironmentVariable("PUBLIC_ROOT_URL") ?? "").Trim().TrimEnd('/');
}
