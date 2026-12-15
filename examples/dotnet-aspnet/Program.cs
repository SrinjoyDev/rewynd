using Microsoft.Data.Sqlite;
using Microsoft.EntityFrameworkCore;
using Shop;

var builder = WebApplication.CreateBuilder(args);

// A local example: listen on loopback only, on $PORT or 8080.
var self = $"http://127.0.0.1:{Environment.GetEnvironmentVariable("PORT") ?? "8080"}";
builder.WebHost.UseUrls(self);

// An in-memory SQLite database, created and seeded at startup. It lives while a connection to it is
// open, so the app holds one for its whole life.
const string database = "Data Source=shop;Mode=Memory;Cache=Shared";
using var keepAlive = new SqliteConnection(database);
keepAlive.Open();
builder.Services.AddDbContext<ShopDb>(options => options.UseSqlite(database));
builder.Services.AddHttpClient("payments", client => client.BaseAddress = new Uri(self));

var app = builder.Build();
using (var scope = app.Services.CreateScope())
{
    scope.ServiceProvider.GetRequiredService<ShopDb>().Database.EnsureCreated();
}

// Healthy endpoint: one query, one log line.
app.MapGet("/api/users/{id}", async (long id, ShopDb db, ILogger<Program> log) =>
{
    var user = await db.Users.FindAsync(id);
    log.LogInformation("Looked up user {Id}", id);
    return user is null ? Results.NotFound() : Results.Ok(user);
});

// BUG 1 — N+1: list the users, then fire one query per user for their order count.
app.MapGet("/api/users", async (ShopDb db, ILogger<Program> log) =>
{
    var users = await db.Users.OrderBy(u => u.Id).ToListAsync();
    log.LogInformation("Listing {Count} users", users.Count);
    var listed = new List<object>();
    foreach (var user in users)
    {
        listed.Add(new { user.Id, user.Name, Orders = await db.Orders.CountAsync(o => o.UserId == user.Id) });
    }
    return listed;
});

// BUG 2 — the payment provider is down: its 502 is passed on to the caller.
app.MapGet("/api/pay", async (ShopDb db, IHttpClientFactory http, ILogger<Program> log) =>
{
    const long order = 1;
    var total = await db.Orders.Where(o => o.Id == order).Select(o => o.Total).SingleAsync();
    log.LogInformation("Charging order {Order} for {Total}", order, total);
    using var response = await http.CreateClient("payments").PostAsJsonAsync("/stub/charge", new { order, amount = total });
    if (!response.IsSuccessStatusCode)
    {
        log.LogWarning("Payment provider answered {Status}", (int)response.StatusCode);
        return Results.Json(new { error = "payment provider unavailable" }, statusCode: StatusCodes.Status502BadGateway);
    }
    return Results.Ok(new { charged = order });
});

// BUG 3 — orders.Item is NOT NULL and the handler leaves it out, so SQLite refuses the row. A failed
// save answers 500 and logs the exception, as EF Core already does: rewynd keeps it once.
app.MapPost("/api/orders", async (ShopDb db, ILogger<Program> log) =>
{
    const long user = 1;
    log.LogInformation("Creating order for user {User}", user);
    var order = new Order { UserId = user, Total = 12.50m };
    db.Orders.Add(order);
    try
    {
        await db.SaveChangesAsync();
    }
    catch (DbUpdateException e)
    {
        log.LogError(e, "Saving the order for user {User} failed", user);
        return Results.Json(new { error = "the database refused the request" }, statusCode: StatusCodes.Status500InternalServerError);
    }
    return Results.Created($"/api/orders/{order.Id}", order);
});

// Stands in for a payment provider that is down, so the example needs no other service.
app.MapPost("/stub/charge", () => Results.Json(new { error = "upstream unavailable" }, statusCode: StatusCodes.Status502BadGateway));

app.Run();
