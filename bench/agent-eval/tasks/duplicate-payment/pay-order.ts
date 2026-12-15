// POST /api/orders/:id/pay — charge the order's card via the payments provider.
function charge(amount, token) {
  return fetch("https://payments.acme.com/v1/charge", {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ amount, token }),
  });
}

export async function payOrder(req, res) {
  log.info("charging");
  const { amount, token } = req.body;
  if (!(await charge(amount, token)).ok) {
    return res.status(502).json({ error: "payment failed" });
  }
  const receipt = await (await charge(amount, token)).json();
  res.json({ orderId: req.params.id, receiptId: receipt.id });
}
