# Runbook: Dead-Letter Queue (DLQ) & Outbox Backlog Triage

> Note: RabbitMQ and Redpanda/Kafka were removed from `compose.yaml` in Slice B of [simplification-plan.md](../simplification-plan.md); outbox events now dispatch directly in-process against PostgreSQL. The PostgreSQL `public.inbox_message` and `public.outbox_event` queries below remain active, while the RabbitMQ broker/shovel commands in Section 3 are historical until Slice C removes the legacy DLQ drill tests.

**Alerts:** `DlqPoisonMessagesDetected`, `OutboxBacklogGrowing`  
**Severity:** Critical (P1)  
**Responsible Owner:** Backend Engineer / SRE Platform  
**Diagnostics:** PostgreSQL (`public.inbox_message`, `public.outbox_event`), worker logs, and worker `/metrics` (Grafana and Alertmanager were retired from `compose.yaml` in Slice A of [simplification-plan.md](../simplification-plan.md)).

---

## 1. Problem Overview & Invariants

The Bliss messaging pipeline consists of:

1. **Transactional Outbox (`public.outbox_event`)**: Stores events atomically within domain transactions.
2. **Background Dispatcher (`internal/outbox`)**: Polls outbox and publishes with AMQP publisher confirms.
3. **Background Worker (`internal/worker`)**: Consumes events, enforces PostgreSQL inbox deduplication, and routes poison messages to DLQ (`public.inbox_message` with `status = 'dead_lettered'`).

> [!CRITICAL]
> **Strict Operational Invariants:**
>
> 1. **Durable Poison Message Quarantine**: Corrupt, malformed, or unprocessable messages MUST NOT block the consumer queue or loop infinitely. They are quarantined to DLQ.
> 2. **Transactional Outbox Durability**: Outbox rows are never permanently deleted upon failure; retries increment `retry_count` up to `max_retries` (default 5).

---

## 2. Immediate Triage & Diagnosis

### Step 1: Inspect Quarantined Dead-Letter Messages

Connect to PostgreSQL and inspect `public.inbox_message`:

```bash
docker compose exec db psql -U bliss_admin -d bliss_dev -c \
  "SELECT id, consumer_name, status, error_message, created_at, left(payload::text, 100) FROM public.inbox_message WHERE status = 'dead_lettered' AND consumer_name = 'bliss-notification-worker' ORDER BY created_at DESC LIMIT 10;"
```

### Step 2: Check Outbox Backlog & Failures

```bash
docker compose exec db psql -U bliss_admin -d bliss_dev -c \
  "SELECT status, count(*), max(retry_count) FROM public.outbox_event GROUP BY status;"
```

### Step 3: Check Worker Container Logs

```bash
docker compose --profile observability logs worker --tail=100 | grep -E "consumer_poison|outbox"
```

---

## 3. Remediation & Safe Actions

### Scenario A: Outbox Backlog Growing (`OutboxBacklogGrowing`)

1. Check if the RabbitMQ broker is unreachable or outbox worker is stopped:
   ```bash
   docker compose --profile observability ps
   ```
2. If RabbitMQ is down, restart the broker:
   ```bash
   docker compose --profile observability restart rabbitmq
   ```
3. Once broker connectivity is restored, the outbox dispatcher automatically drains pending rows with publisher confirms.

### Scenario B: Poison Payload Quarantined in DLQ (`DlqPoisonMessagesDetected`)

1. Review the quarantine `error_message` in `public.inbox_message`:
   - If `validation failed`: A schema migration or field format was omitted by producer.
   - If `unmarshal failed`: A publisher serialized invalid JSON.
2. Resolve the underlying root cause:
   - If code / schema bug: deploy the application fix or execute the missing database migration.
   - If corrupt payload: patch data at the source.
3. Replay the quarantined message:
   - **Supported Dynamic Shovel Replay (Recommended):** Use RabbitMQ Dynamic Shovel to move quarantined messages from the dead-letter queue back to the notifications queue for reprocessing. The `rabbitmq_shovel` plugin is pre-configured and enabled in the observability profile:
     ```bash
     # Move quarantined dead letters directly from DLQ back to notifications queue
     docker compose --profile observability exec rabbitmq rabbitmqctl set_parameter shovel dlq-recovery \
       '{"src-uri": "amqp://bliss:<rabbitmq_password>@127.0.0.1:5672/", "src-queue": "bliss.notifications.v1.dead", "dest-uri": "amqp://bliss:<rabbitmq_password>@127.0.0.1:5672/", "dest-queue": "bliss.notifications.v1", "src-delete-after": "queue-length"}'
     ```
     > [!NOTE]
     > Directing replay to `dest-queue: "bliss.notifications.v1"` bypasses the `bliss.events.v1` topic exchange, avoiding the `dead.*` routing key binding that would otherwise loop `dead.notifications` straight back into the DLQ. Setting `src-delete-after: "queue-length"` instructs RabbitMQ to shovel all currently quarantined messages and then automatically delete the shovel definition once drained.
   - **Inspect Shovel Progress:**
     Verify that the shovel has drained the dead-letter queue:
     ```bash
     docker compose --profile observability exec rabbitmq rabbitmqctl shovel_status
     ```
   - **Replay Execution & Invariant Preservation:**
     When the replayed message arrives, the worker's `claimMessage` detects that the message was quarantined (`status = 'dead_lettered'`). It atomically transitions the inbox state back to `processing`, executes the event handler, and upon handler success updates the inbox to `processed`.
   - **Warning on Manual SQL Overwrites:**
     > [!WARNING]
     > DO NOT manually execute `UPDATE public.inbox_message SET status = 'processed'`! Manually changing status to `processed` bypasses domain event execution, leaving side effects unhandled while falsely marking the message completed.
4. If the message was an irrecoverable test or malformed probe:
   - Document reason and leave archived in `public.inbox_message` for audit trail.

---

## 4. Verification & Recovery Confirmation

1. Confirm dead-lettered records return to `0` in PostgreSQL (`SELECT count(*) FROM public.inbox_message WHERE status = 'dead_lettered' AND consumer_name = 'bliss-notification-worker';`) and verify `rabbitmq_dlq_messages_gauge` drops to `0` on the worker `/metrics` endpoint (synchronized automatically on message processing and periodic sweeps).
2. Confirm pending outbox rows drop below `5` in PostgreSQL (`SELECT count(*) FROM public.outbox_event WHERE status = 'pending';`) and via `outbox_pending_events_gauge` on `/metrics`.
3. Confirm no new `consumer_poison` errors appear in `docker compose --profile observability logs worker --tail=100` (historical note: automated Alertmanager resolution no longer applies after removing Alertmanager from `compose.yaml`).
