using Azure.Core;
using Azure.Identity;
using Npgsql;

namespace Calculator;

internal static class Database
{
    // Microsoft Entra scope of Azure Database for PostgreSQL.
    private const string AzureScope = "https://ossrdbms-aad.database.windows.net/.default";

    /// <summary>
    /// Creates the data source for <paramref name="connectionString"/>. auth
    /// "password" (or empty) uses its password; "azure" uses a Microsoft Entra
    /// token of DefaultAzureCredential instead (the workload's managed identity
    /// through Azure Workload Identity, or az login locally), renewed well
    /// before the token's hour runs out.
    /// </summary>
    public static NpgsqlDataSource CreateDataSource(string connectionString, string? auth)
    {
        var builder = new NpgsqlDataSourceBuilder(connectionString);
        switch (auth?.Trim().ToLowerInvariant())
        {
            case null or "" or "password":
                break;
            case "azure":
                var credential = new DefaultAzureCredential();
                builder.ConnectionStringBuilder.Password = null;
                builder.UsePeriodicPasswordProvider(
                    async (_, cancellationToken) => (await credential.GetTokenAsync(
                        new TokenRequestContext([AzureScope]), cancellationToken)).Token,
                    TimeSpan.FromMinutes(30), TimeSpan.FromSeconds(10));
                break;
            default:
                throw new InvalidOperationException($"DATABASE_AUTH must be password or azure, not \"{auth}\"");
        }
        return builder.Build();
    }
}
