# Follow a refund through an AI workflow

Trace the LumberBot example from a customer message through retrieval and a human decision. Check the order separately from the workflow at each boundary.

## Submit a refund from a terminal

From the Forest repository root build the example and run it from a temporary folder. The program writes `lumberbot.db` in its working directory. A new directory gives you a fresh set of order IDs. The model and payment actions are local simulations.

```bash
work=$(mktemp -d)
(cd examples && go build -o "$work/support" ./16_ai_support_agent)
(cd "$work" && PORT=127.0.0.1:8086 ./support)
```

In another terminal, use `curl` and `jq` to create a paid order, index the return policy and save the ID of the review. The separate reads after triage show the business record and the workflow record.

```bash
api=http://127.0.0.1:8086/api/v1
curl -fsS "$api/orders" --json '{"order_no":"ORD-2026-001","email":"buyer@example.test","amount_cents":12900}'
curl -fsS "$api/policies" --json '{"id":"damage","title":"Damaged goods","content":"Damaged lumber qualifies for a refund within 30 days pending manager approval."}'
run=$(curl -fsS "$api/triage" --json '{"order_no":"ORD-2026-001","reason":"My lumber arrived damaged within 30 days. Please refund."}' | jq -er .run_id)
curl -fsS "$api/orders/ORD-2026-001" | jq .status
curl -fsS "$api/runs/$run" | jq .status
```

Expect `"refund_pending"` and `"awaiting_approval"`. Now exercise the refusal before approving. A guest must receive 403 and the order must still be pending.

```bash
curl -i "$api/approvals/$run" --json '{"approver":"guest"}'
curl -fsS "$api/orders/ORD-2026-001" | jq .status
curl -fsS "$api/approvals/$run" --json '{"approver":"manager"}'
curl -fsS "$api/orders/ORD-2026-001" | jq .status
```

The last read should return `"refunded"`. The sample trusts a string sent by the caller. For a real approval, derive the reviewer from an authenticated session and check their authority over the order. Press **Ctrl+C** in the server terminal when finished.

## Run the complete scenario

Open [the support agent source](/examples/16_ai_support_agent) and read `app_e2e_test.go` alongside `app.go`. Run the test from the repository root using the examples module.

```bash
cd examples
go test -count=1 -v ./16_ai_support_agent -run '^TestLumberBotAISupportAndRefundApprovalE2E$'
```

Expect a line beginning with `--- PASS: TestLumberBotAISupportAndRefundApprovalE2E`. The example uses a local model implementation, a memory index, a temporary SQLite database and a test HTTP server. No provider key or payment account is required. “Refunded” refers to the example's order record.

## Read the state transitions

The test seeds a paid order and a policy about damaged goods. The [retrieval index](/docs/ai-workflows-mcp/retrieval) supplies the policy when the customer submits a damaged-order request. The handler starts a workflow and returns its generated run ID. Save that ID if you repeat the HTTP flow. An order number and a workflow run ID address different records.

| Request under `/api/v1` | What to verify |
| --- | --- |
| `POST /orders` | The order starts as `paid`. |
| `POST /policies` | The policy is indexed and can be retrieved by the next request. |
| `POST /triage` | The response names the policy and includes a pending run ID. |
| `GET /orders/ORD-2026-001` | The business record is `refund_pending`. |
| `GET /runs/{runID}` | The workflow is `awaiting_approval`. |
| `POST /approvals/{runID}` | With the example approver, the workflow completes. |
| A second order read | The order now reports `refunded`. |

Follow the order and workflow together. A rejected attempt leaves the workflow waiting, so a manager can still review the same run.

```mermaid
flowchart TD
    A["Paid order"] --> B["Triage the request"]
    B --> C["Refund pending"]
    C --> D{"Manager approval?"}
    D -->|Guest| E["403"]
    E --> C
    D -->|Manager| F["Resume the workflow"]
    F --> G["Order refunded"]
```

Find `triage_and_mark_pending`, `manager_approval` and `finalize_refund` in the source. The model contributes a triage response. The explicit workflow step controls when the order can move to its final state.

## Check what the assertions protect

The test includes a synthetic identifier in the reason. It checks for a masking marker and separately asserts that the original value is absent from the response. Looking only for the marker could miss a second copy of the identifier later in the message. The response check says nothing about application logs or saved workflow state. Inspect those paths independently when adapting this example.

The SSE check also uses more than one assertion. It expects a policy hit, relevant text and a `done` event. If it sees useful text and then times out, inspect the terminal event and connection handling in [streaming](/docs/ai-workflows-mcp/streaming).

## Extend the test before using this pattern

Notice the request with `"approver":"guest"` before the valid decision. The route returns 403. The next two reads prove the order and workflow are still pending. In a scratch copy add a second rejected attempt and verify that the manager can still approve once. Replace the sample's caller-supplied approver field with the authenticated reviewer's identity in a real service. Verify that a repeated decision cannot trigger another payment operation.

For recovery across processes, work through [durable workflows](/docs/ai-workflows-mcp/durable-workflows). If the pending operation is a proposed model tool call, compare the separate [approval ledger](/docs/ai-workflows-mcp/approvals) pattern.
