using System.Diagnostics;
using System.Net.Http.Json;
using System.Text.Json;
using System.Text.Json.Serialization;
using HotChocolate;
using Microsoft.AspNetCore.DataProtection;

namespace Calculator;

public sealed class Catalog(HttpClient client, ILogger<Catalog> logger, IDataProtectionProvider protection)
{
    public async Task<CatalogProduct[]> Load(CancellationToken cancellationToken)
    {
        using var activity = Telemetry.Activities.StartActivity("Load calculator catalog");
        try
        {
            var productsTask = Query<ProductData>(
                Environment.GetEnvironmentVariable("PRODUCT_API_URL") ?? "http://product:8080/product/api/graphql",
                "{products{id productId name}}", cancellationToken);
            var pricesTask = Query<PriceData>(
                Environment.GetEnvironmentVariable("PRICING_API_URL") ?? "http://pricing:8080/pricing/api/graphql",
                "{prices{productnumber price defined}}", cancellationToken);
            await Task.WhenAll(productsTask, pricesTask);
            var products = (await productsTask).Products ?? throw new JsonException("Missing products.");
            var prices = (await pricesTask).Prices ?? throw new JsonException("Missing prices.");
            var lookup = new Dictionary<string, SourcePrice>(StringComparer.Ordinal);
            foreach (var price in prices)
                if (price is null || string.IsNullOrWhiteSpace(price.Productnumber) ||
                    !lookup.TryAdd(price.Productnumber, price))
                    throw new JsonException("Invalid or duplicate price.");
            var ids = new HashSet<string>(StringComparer.Ordinal);
            foreach (var product in products)
                if (product is null || string.IsNullOrWhiteSpace(product.Id) ||
                    string.IsNullOrWhiteSpace(product.ProductId) || product.Name is null || !ids.Add(product.Id))
                    throw new JsonException("Invalid or duplicate product.");
            return products.Select(product => new CatalogProduct(product.Id, product.ProductId, product.Name,
                lookup.TryGetValue(product.ProductId, out var price) && price.Defined ? price.Price : null)).ToArray();
        }
        catch (Exception ex) when (ex is HttpRequestException or JsonException or InvalidOperationException or OperationCanceledException)
        {
            cancellationToken.ThrowIfCancellationRequested();
            logger.LogError(ex, "Load calculator products and prices");
            activity?.SetStatus(ActivityStatusCode.Error, "Source unavailable");
            throw Error("Products or prices could not be loaded. Please try again.", "SOURCE_UNAVAILABLE");
        }
    }

    public async Task<Calculation> Calculate(CalculationItem[] items, CancellationToken cancellationToken)
    {
        using var activity = Telemetry.Activities.StartActivity("Calculate totals");
        activity?.SetTag("calculator.line.count", items.Length);
        if (items.Any(item => item.Amount < 0) ||
            items.Select(item => item.ProductId).Distinct(StringComparer.Ordinal).Count() != items.Length)
        {
            activity?.SetStatus(ActivityStatusCode.Error, "Invalid calculation items");
            Telemetry.Calculations.Add(1, new KeyValuePair<string, object?>("outcome", "invalid"));
            logger.LogWarning("Reject calculation with invalid amounts or duplicate product IDs");
            throw Error("Amounts must be non-negative and product IDs must be unique.", "INVALID_ITEMS");
        }
        if (items.Length == 0)
        {
            Telemetry.Calculations.Add(1, new KeyValuePair<string, object?>("outcome", "success"));
            return Snapshot([], 0);
        }
        var lines = new List<CalculationLine>();
        decimal total = 0;
        try
        {
            var products = (await Load(cancellationToken)).ToDictionary(product => product.Id, StringComparer.Ordinal);
            foreach (var item in items)
            {
                if (!products.TryGetValue(item.ProductId, out var product))
                {
                    activity?.SetStatus(ActivityStatusCode.Error, "Product unavailable");
                    logger.LogWarning("Reject calculation with an unavailable product");
                    throw Error("A selected product is no longer available.", "PRODUCT_UNAVAILABLE");
                }
                if (product.Price is not { } price)
                {
                    activity?.SetStatus(ActivityStatusCode.Error, "Price undefined");
                    logger.LogWarning("Reject calculation with an undefined price");
                    throw Error("A selected product has no defined price.", "PRICE_UNDEFINED");
                }
                var line = checked(price * item.Amount);
                total = checked(total + line);
                lines.Add(new CalculationLine(product, item.Amount, line));
            }
        }
        catch (OverflowException ex)
        {
            logger.LogWarning(ex, "Calculator total exceeds decimal range");
            activity?.SetStatus(ActivityStatusCode.Error, "Calculation overflow");
            Telemetry.Calculations.Add(1, new KeyValuePair<string, object?>("outcome", "overflow"));
            throw Error("The calculation exceeds the supported price range.", "CALCULATION_OVERFLOW");
        }
        catch (GraphQLException)
        {
            activity?.SetStatus(ActivityStatusCode.Error, "Calculation failed");
            Telemetry.Calculations.Add(1, new KeyValuePair<string, object?>("outcome", "error"));
            throw;
        }
        Telemetry.Calculations.Add(1, new KeyValuePair<string, object?>("outcome", "success"));
        return Snapshot(lines.ToArray(), total);
    }

    private Calculation Snapshot(CalculationLine[] lines, decimal total)
    {
        var calculation = new Calculation(lines, total);
        var payload = JsonSerializer.Serialize(new SnapshotPayload(Guid.NewGuid().ToString(), calculation));
        return calculation with { Snapshot = protection.CreateProtector("calculator.snapshot.v1").Protect(payload) };
    }

    private async Task<T> Query<T>(string url, string query, CancellationToken cancellationToken) where T : class
    {
        using var response = await client.PostAsJsonAsync(url, new { query }, cancellationToken);
        response.EnsureSuccessStatusCode();
        var result = await response.Content.ReadFromJsonAsync<GraphResult<T>>(cancellationToken);
        if (result?.Errors is { Length: > 0 })
            throw new InvalidOperationException("GraphQL source returned errors.");
        return result?.Data ?? throw new JsonException("GraphQL source returned no data.");
    }

    private static GraphQLException Error(string message, string code) =>
        new(ErrorBuilder.New().SetMessage(message).SetCode(code).Build());
}

public record CatalogProduct(string Id, string ProductId, string Name, decimal? Price);
public record CalculationItem(string ProductId, int Amount);
public record CalculationLine(CatalogProduct Product, int Amount, decimal LineTotal);
public record Calculation(CalculationLine[] Lines, decimal Total, string Snapshot = "");
record SnapshotPayload(string Id, Calculation Calculation);
record GraphResult<T>(T? Data, JsonElement[]? Errors) where T : class;
record ProductData(SourceProduct[]? Products);
record PriceData(SourcePrice[]? Prices);
record SourceProduct([property: JsonRequired] string Id, [property: JsonRequired] string ProductId,
    [property: JsonRequired] string Name);
record SourcePrice([property: JsonRequired] string Productnumber, [property: JsonRequired] decimal Price,
    [property: JsonRequired] bool Defined);
