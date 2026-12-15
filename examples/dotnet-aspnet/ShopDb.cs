using Microsoft.EntityFrameworkCore;

namespace Shop;

public class User
{
    public long Id { get; set; }
    public string Name { get; set; } = null!;
    public string Email { get; set; } = null!;
}

public class Order
{
    public long Id { get; set; }
    public long UserId { get; set; }
    public string Item { get; set; } = null!; // a non-nullable string: NOT NULL in the table
    public decimal Total { get; set; }
}

public class ShopDb(DbContextOptions<ShopDb> options) : DbContext(options)
{
    public DbSet<User> Users => Set<User>();
    public DbSet<Order> Orders => Set<Order>();

    protected override void OnModelCreating(ModelBuilder model)
    {
        model.Entity<User>().HasData(
            new User { Id = 1, Name = "Ada", Email = "ada@example.com" },
            new User { Id = 2, Name = "Grace", Email = "grace@example.com" },
            new User { Id = 3, Name = "Alan", Email = "alan@example.com" },
            new User { Id = 4, Name = "Edsger", Email = "edsger@example.com" },
            new User { Id = 5, Name = "Barbara", Email = "barbara@example.com" },
            new User { Id = 6, Name = "Ken", Email = "ken@example.com" });
        model.Entity<Order>().HasData(
            new Order { Id = 1, UserId = 1, Item = "keyboard", Total = 49.00m },
            new Order { Id = 2, UserId = 1, Item = "mouse", Total = 19.99m },
            new Order { Id = 3, UserId = 3, Item = "monitor", Total = 189.00m });
    }
}
