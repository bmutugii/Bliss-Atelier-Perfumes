import http from 'k6/http';
import { check } from 'k6';
import { Rate, Trend } from 'k6/metrics';

const targetUrl = (__ENV.TARGET_URL || 'http://127.0.0.1:8080').replace(/\/+$/, '');
const mode = __ENV.R30_MODE || 'smoke';

const readDuration = new Trend('r30_read_duration', true);
const writeDuration = new Trend('r30_write_duration', true);
const unexpected5xx = new Rate('r30_unexpected_5xx');

function buildScenarios() {
  if (mode === 'baseline-readonly') {
    return {
      steady_reads: {
        executor: 'constant-arrival-rate',
        rate: 10,
        timeUnit: '1s',
        duration: __ENV.R30_STEADY_DURATION || '30s',
        preAllocatedVUs: 20,
        maxVUs: 40,
      },
    };
  }
  if (mode === 'soak') {
    return {
      soak: {
        executor: 'constant-arrival-rate',
        rate: 10,
        timeUnit: '1s',
        duration: __ENV.R30_SOAK_DURATION || '2h',
        preAllocatedVUs: 20,
        maxVUs: 50,
      },
    };
  }
  const steadyDur = mode === 'full' ? (__ENV.R30_STEADY_DURATION || '30m') : (__ENV.R30_STEADY_DURATION || '20s');
  const burstDur = mode === 'full' ? (__ENV.R30_BURST_DURATION || '10m') : (__ENV.R30_BURST_DURATION || '15s');
  return {
    warmup: {
      executor: 'constant-arrival-rate',
      rate: 5,
      timeUnit: '1s',
      duration: '10s',
      preAllocatedVUs: 10,
      maxVUs: 20,
    },
    steady: {
      executor: 'constant-arrival-rate',
      rate: 10,
      timeUnit: '1s',
      duration: steadyDur,
      startTime: '10s',
      preAllocatedVUs: 20,
      maxVUs: 40,
    },
    burst: {
      executor: 'constant-arrival-rate',
      rate: 30,
      timeUnit: '1s',
      duration: burstDur,
      startTime: mode === 'full' ? '30m10s' : '30s',
      preAllocatedVUs: 30,
      maxVUs: 80,
    },
  };
}

export const options = {
  scenarios: buildScenarios(),
  thresholds: {
    r30_read_duration: ['p(95)<300'],
    r30_write_duration: ['p(95)<700'],
    r30_unexpected_5xx: ['rate<0.005'],
  },
};

const vuOrders = {};

function vuHeaders(extra) {
  const oct = ((__VU - 1) % 250) + 1;
  return Object.assign(
    {
      'X-Forwarded-For': `198.51.100.${oct}`,
    },
    extra || {}
  );
}

function record(res, isWrite) {
  unexpected5xx.add(res.status >= 500 || res.status === 0);
  if (isWrite) {
    writeDuration.add(res.timings.duration);
  } else {
    readDuration.add(res.timings.duration);
  }
}

export default function () {
  if (mode === 'baseline-readonly') {
    const r = Math.random();
    const path = r < 0.5 ? '/api/catalog' : r < 0.8 ? '/' : '/api/health/ready';
    const res = http.get(`${targetUrl}${path}`, { headers: vuHeaders() });
    record(res, false);
    check(res, { 'status is 200': (x) => x.status === 200 });
    return;
  }

  const roll = Math.random();
  if (roll < 0.70) {
    const path = roll < 0.45 ? '/api/catalog' : '/';
    const res = http.get(`${targetUrl}${path}`, { headers: vuHeaders() });
    record(res, false);
    check(res, { 'read 200': (x) => x.status === 200 });
    return;
  }

  if (roll < 0.90) {
    const known = vuOrders[__VU];
    if (known) {
      const res = http.get(`${targetUrl}/api/orders/${known.id}/payment-status`, {
        headers: vuHeaders({ 'X-Guest-Token': known.token }),
      });
      record(res, false);
      check(res, { 'poll 200': (x) => x.status === 200 });
      return;
    }
    const res = http.get(`${targetUrl}/api/catalog`, { headers: vuHeaders() });
    record(res, false);
    check(res, { 'fallback read 200': (x) => x.status === 200 });
    return;
  }

  if (roll < 0.95) {
    const productNum = ((__VU + __ITER) % 22) + 1;
    const payload = JSON.stringify({
      customer: {
        name: `R30 Shopper ${__VU}`,
        phone: `0700${String((__VU * 1000 + __ITER) % 1000000).padStart(6, '0')}`,
        location: 'Bliss Atelier showroom',
        delivery: 'showroom_pickup',
        notes: 'r30-load',
        payment: 'pay_now',
      },
      items: [{ id: `p${productNum}`, qty: 1 }],
    });
    const idemKey = `r30-${__VU}-${__ITER}-${Date.now()}`;
    const res = http.post(`${targetUrl}/api/orders`, payload, {
      headers: vuHeaders({
        'Content-Type': 'application/json',
        'Idempotency-Key': idemKey,
        'X-Checkout-Token': `r30-vu-${__VU}`,
      }),
    });
    record(res, true);
    const ok = check(res, {
      'order created or rate-limited': (x) => x.status === 201 || x.status === 200 || x.status === 429,
    });
    if (ok && (res.status === 201 || res.status === 200)) {
      try {
        const body = res.json();
        if (body && body.order && body.order.id) {
          vuOrders[__VU] = {
            id: body.order.id,
            token: body.guest_token || `r30-vu-${__VU}`,
          };
        }
      } catch (_) {}
    }
    return;
  }

  if (roll < 0.98) {
    const res = http.post(
      `${targetUrl}/api/events/funnel`,
      JSON.stringify({
        event_id: `r30-evt-${__VU}-${__ITER}-${Date.now()}`,
        session_id: `r30-sess-${__VU}`,
        event_type: 'catalog_view',
        path: '/',
      }),
      { headers: vuHeaders({ 'Content-Type': 'application/json' }) }
    );
    record(res, true);
    check(res, { 'funnel event accepted': (x) => x.status >= 200 && x.status < 300 });
    return;
  }

  const res = http.get(`${targetUrl}/api/health/ready`, { headers: vuHeaders() });
  record(res, false);
  check(res, { 'ready 200': (x) => x.status === 200 });
}
