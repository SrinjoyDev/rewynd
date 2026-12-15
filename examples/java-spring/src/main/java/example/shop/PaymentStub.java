package example.shop;

import java.util.Map;

import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RestController;

// Stands in for a payment provider that is down, so the example needs no other service.
@RestController
class PaymentStub {
  @PostMapping("/stub/charge")
  ResponseEntity<Map<String, String>> charge() {
    return ResponseEntity.status(HttpStatus.BAD_GATEWAY).body(Map.of("error", "upstream unavailable"));
  }
}
