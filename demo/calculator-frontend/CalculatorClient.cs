using System.Net.Http.Json;
using System.Text.Json;
using System.Text.Json.Serialization;

namespace CalculatorFrontend;

public sealed class CalculatorClient(HttpClient client)
{
    public async Task<Product[]> Products(CancellationToken cancellationToken) =>
        (await Query<ProductsData>("query CalculatorProducts{products{id productId name price}}", null, cancellationToken)).Products
        ?? throw new JsonException("Calculator returned no products.");

    public async Task<Calculation> Calculate(Item[] items, CancellationToken cancellationToken) =>
        (await Query<CalculationData>(
            "query CalculateTotals($items:[CalculationItemInput!]!){calculate(items:$items){snapshot lines{product{id productId name price} amount lineTotal} total}}",
            new { items }, cancellationToken)).Calculate
        ?? throw new JsonException("Calculator returned no calculation.");

    private const string SavedFields = "id created calculation{lines{product{id productId name price} amount lineTotal} total}";
    public async Task<SavedCalculation[]> Saved(CancellationToken token) =>
        (await Query<SavedData>("query SavedCalculations{savedCalculations{" + SavedFields + "}}", null, token)).SavedCalculations
        ?? throw new JsonException("Calculator returned no saved calculations.");
    public async Task<SavedCalculation> Save(string snapshot, CancellationToken token) =>
        (await Query<SaveData>("mutation SaveCalculation($snapshot:String!){saveCalculation(snapshot:$snapshot){" + SavedFields + "}}",
            new { snapshot }, token)).SaveCalculation ?? throw new JsonException("Calculator did not save the calculation.");
    public async Task<bool> Delete(string id, CancellationToken token) =>
        (await Query<DeleteData>("mutation DeleteCalculation($id:ID!){deleteCalculation(id:$id)}", new { id }, token)).DeleteCalculation;

    private async Task<T> Query<T>(string query, object? variables, CancellationToken cancellationToken) where T : class
    {
        using var response = await client.PostAsJsonAsync("", new { query, variables }, cancellationToken);
        response.EnsureSuccessStatusCode();
        var result = await response.Content.ReadFromJsonAsync<Result<T>>(cancellationToken);
        if (result?.Errors is { Length: > 0 } errors)
            throw new InvalidOperationException(string.Join(" ", errors.Select(error => error.Message)));
        return result?.Data ?? throw new JsonException("Calculator returned no data.");
    }
}

public record Product([property: JsonRequired] string Id, [property: JsonRequired] string ProductId,
    [property: JsonRequired] string Name, [property: JsonRequired] decimal? Price);
public record Item(string ProductId, int Amount);
public record Line([property: JsonRequired] Product Product, [property: JsonRequired] int Amount,
    [property: JsonRequired] decimal LineTotal);
public record Calculation([property: JsonRequired] Line[] Lines, [property: JsonRequired] decimal Total, string Snapshot = "");
public record SavedCalculation(string Id, DateTime Created, Calculation Calculation);
record SavedData(SavedCalculation[]? SavedCalculations);
record SaveData(SavedCalculation? SaveCalculation);
record DeleteData([property: JsonRequired] bool DeleteCalculation);
record ProductsData(Product[]? Products);
record CalculationData(Calculation? Calculate);
record Result<T>(T? Data, ApiError[]? Errors) where T : class;
record ApiError(string Message);
