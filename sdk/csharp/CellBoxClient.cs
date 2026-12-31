using System.Net.Http;
using System.Net.Http.Headers;
using System.Text;
using System.Text.Json;
using System.Threading.Tasks;

namespace CellBox.Sdk;

public sealed class CellBoxClient
{
    private readonly HttpClient _http;
    private readonly string _baseUrl;

    public CellBoxClient(string baseUrl, string? apiKey = null, HttpClient? httpClient = null)
    {
        _baseUrl = baseUrl.TrimEnd('/');
        _http = httpClient ?? new HttpClient();
        if (!string.IsNullOrEmpty(apiKey))
        {
            _http.DefaultRequestHeaders.Authorization = new AuthenticationHeaderValue("Bearer", apiKey);
        }
    }

    public async Task<string> RunCodeAsync(string language, string code)
    {
        var payload = JsonSerializer.Serialize(new { language, code });
        using var content = new StringContent(payload, Encoding.UTF8, "application/json");
        var resp = await _http.PostAsync($"{_baseUrl}/v1/code/run", content);
        resp.EnsureSuccessStatusCode();
        return await resp.Content.ReadAsStringAsync();
    }

    public async Task<string> GetFleetSummaryAsync()
    {
        return await _http.GetStringAsync($"{_baseUrl}/v1/sandboxes/summary");
    }
}
