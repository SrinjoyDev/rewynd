package example.shop;

import java.math.BigDecimal;
import java.util.List;
import java.util.Map;

import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.core.env.Environment;
import org.springframework.dao.DataAccessException;
import org.springframework.http.HttpStatus;
import org.springframework.http.HttpStatusCode;
import org.springframework.http.MediaType;
import org.springframework.http.ResponseEntity;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.core.RowMapper;
import org.springframework.web.bind.annotation.ExceptionHandler;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;
import org.springframework.web.client.RestClient;

@RestController
@RequestMapping("/api")
class ShopController {
  private static final Logger log = LoggerFactory.getLogger(ShopController.class);

  record User(long id, String name, String email) {}

  record UserOrders(long id, String name, long orders) {}

  private static final RowMapper<User> USER =
      (rs, n) -> new User(rs.getLong("id"), rs.getString("name"), rs.getString("email"));

  private final JdbcTemplate db;
  private final RestClient http;
  private final Environment env;

  ShopController(JdbcTemplate db, RestClient.Builder http, Environment env) {
    this.db = db;
    this.http = http.build();
    this.env = env;
  }

  // Healthy endpoint: one query, one log line.
  @GetMapping("/users/{id}")
  ResponseEntity<User> user(@PathVariable long id) {
    List<User> found = db.query("SELECT id, name, email FROM users WHERE id = ?", USER, id);
    log.info("looked up user {}", id);
    return found.isEmpty() ? ResponseEntity.notFound().build() : ResponseEntity.ok(found.getFirst());
  }

  // BUG 1 — N+1: list the users, then fire one query per user for their order count.
  @GetMapping("/users")
  List<UserOrders> users() {
    log.info("listing users");
    return db.query("SELECT id, name, email FROM users ORDER BY id", USER).stream()
        .map(u -> new UserOrders(u.id(), u.name(),
            db.queryForObject("SELECT COUNT(*) FROM orders WHERE user_id = ?", Long.class, u.id())))
        .toList();
  }

  // BUG 2 — the payment provider is down: its 502 is passed on to the caller.
  @GetMapping("/pay")
  ResponseEntity<Map<String, String>> pay() {
    long order = 1;
    BigDecimal total = db.queryForObject("SELECT total FROM orders WHERE id = ?", BigDecimal.class, order);
    log.info("charging order {} for {}", order, total);
    HttpStatusCode status = http.post()
        .uri("http://127.0.0.1:{port}/stub/charge", env.getRequiredProperty("local.server.port"))
        .contentType(MediaType.APPLICATION_JSON)
        .body(Map.of("order", order, "amount", total))
        .exchange((request, response) -> response.getStatusCode());
    if (status.isError()) {
      log.warn("payment provider answered {}", status.value());
      return ResponseEntity.status(HttpStatus.BAD_GATEWAY).body(Map.of("error", "payment provider unavailable"));
    }
    return ResponseEntity.ok(Map.of("charged", String.valueOf(order)));
  }

  // BUG 3 — orders.total is NOT NULL and the insert leaves it out, so H2 refuses the row.
  @PostMapping("/orders")
  ResponseEntity<Map<String, Long>> createOrder() {
    long user = 1;
    log.info("creating order for user {}", user);
    db.update("INSERT INTO orders (user_id, item) VALUES (?, ?)", user, "notebook");
    return ResponseEntity.status(HttpStatus.CREATED).body(Map.of("user", user));
  }

  // A failed query answers 500. The agent records the driver's exception on the query's span; a
  // handled exception does not reach the server span, so the request carries that one exception.
  @ExceptionHandler(DataAccessException.class)
  ResponseEntity<Map<String, String>> dataAccessFailed(DataAccessException e) {
    log.error("request failed: {}", e.getMostSpecificCause().getMessage());
    return ResponseEntity.internalServerError().body(Map.of("error", "the database refused the request"));
  }
}
