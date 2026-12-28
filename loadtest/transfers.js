// A load test of transfers, through the gateway, the way clients call it.
// setup() signs up the users from one address, so start the services with
// GATEWAY_IP_LIMIT=1000 first, and TRANSFER_RISK_MAX_COUNT=1000, because each
// user sends more than the usual limit. Then transfers arrive at a set rate, however
// slowly we answer: an open model, like real traffic.
import http from 'k6/http';
import { check, fail } from 'k6';

const BASE_URL = __ENV.BASE_URL || 'http://localhost:8080';
// The gateway allows a user 120 requests a minute. In both profiles they send about half that.
const PROFILES = {
  smoke: {
    users: 20,
    stages: [
      { duration: '5s', target: 15 },
      { duration: '15s', target: 15 },
    ],
  },
  full: {
    users: 50,
    stages: [
      { duration: '30s', target: 40 }, // up to 40 transfers a second
      { duration: '45s', target: 40 }, // hold it there
      { duration: '15s', target: 0 }, // and back down
    ],
  },
};
const PROFILE = PROFILES[__ENV.PROFILE || 'full'];
if (!PROFILE) {
  throw new Error(`PROFILE must be one of ${Object.keys(PROFILES).join(', ')}`);
}
const PASSWORD = 'correct horse battery staple';

export const options = {
  setupTimeout: '2m',
  scenarios: {
    transfers: {
      executor: 'ramping-arrival-rate',
      startRate: 5,
      timeUnit: '1s',
      preAllocatedVUs: 20,
      maxVUs: 100,
      stages: PROFILE.stages,
    },
  },
  // If any of these fails, so does the run, with an exit code CI can see.
  thresholds: {
    'http_req_failed{name:transfer}': ['rate<0.01'],
    'http_req_duration{name:transfer}': ['p(95)<200', 'p(99)<500'],
    checks: ['rate>0.99'],
    // Transfers k6 couldn't send in time, because we answered too slowly. Without this they
    // would only be missing from the results.
    dropped_iterations: ['count<1'],
  },
  summaryTrendStats: ['med', 'p(95)', 'p(99)', 'max'],
};

// Every request sends JSON, a token if there is one, a new Idempotency-Key,
// and a name, so its numbers get a line of their own.
function params(token, name) {
  const headers = { 'Content-Type': 'application/json', 'Idempotency-Key': crypto.randomUUID() };
  if (token) headers.Authorization = `Bearer ${token}`;
  return { headers, tags: { name } };
}

// post sends a request in setup, where anything unexpected stops the test.
function post(path, body, token, name, status) {
  const res = http.post(`${BASE_URL}${path}`, JSON.stringify(body), params(token, name));
  if (res.status === 429) {
    fail('rate limited: start the services with GATEWAY_IP_LIMIT=1000');
  }
  if (!check(res, { [`${name}: ${status}`]: (r) => r.status === status })) {
    fail(`${name}: got ${res.status}, want ${status}: ${res.body}`);
  }
  return res;
}

// Each user registers, logs in, opens a wallet, and deposits $1,000.
export function setup() {
  const run = Date.now();
  const users = [];
  for (let i = 0; i < PROFILE.users; i++) {
    const email = `load-${run}-${i}@example.com`;
    post('/v1/auth/register', { email, password: PASSWORD }, null, 'register', 201);
    const token = post('/v1/auth/login', { email, password: PASSWORD }, null, 'login', 200)
      .json('access_token');
    const wallet = post('/v1/wallets', { currency: 'USD' }, token, 'wallet', 201).json('id');
    post(`/v1/wallets/${wallet}/deposits`, { amount: 100000, currency: 'USD' }, token, 'deposit', 201);
    users.push({ token, wallet });
  }
  return users;
}

// One iteration is one transfer of a dollar, to someone else.
export default function (users) {
  const i = Math.floor(Math.random() * users.length);
  const j = (i + 1 + Math.floor(Math.random() * (users.length - 1))) % users.length;
  const res = http.post(`${BASE_URL}/v1/transfers`, JSON.stringify({
    from: users[i].wallet, to: users[j].wallet, amount: 100, currency: 'USD',
  }), params(users[i].token, 'transfer'));
  // A transfer that was refused is a 201 too.
  check(res, {
    'transfer: 201': (r) => r.status === 201,
    'transfer: completed': (r) => r.status === 201 && r.json('status') === 'completed',
  });
}

// k6's own summary is long. This one fits a terminal: the transfers, their
// latency, and every threshold, passed or failed.
export function handleSummary(data) {
  const m = data.metrics;
  const ms = (v) => `${v.toFixed(0)} ms`;
  const d = m['http_req_duration{name:transfer}'].values;
  const failed = m['http_req_failed{name:transfer}'].values.rate * 100;
  const lines = [
    '',
    `transfers  ${m.iterations.values.count}, ${failed.toFixed(2)}% failed`,
    `latency    med ${ms(d.med)}, p95 ${ms(d['p(95)'])}, p99 ${ms(d['p(99)'])}, max ${ms(d.max)}`,
    '',
  ];
  for (const [name, metric] of Object.entries(m)) {
    for (const [rule, { ok }] of Object.entries(metric.thresholds || {})) {
      lines.push(`${ok ? '✓' : '✗'} ${name}: ${rule}`);
    }
  }
  return { stdout: lines.join('\n') + '\n' };
}
