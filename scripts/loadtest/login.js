import http from 'k6/http';
import { check, sleep } from 'k6';

// Purpose: register a unique account, log in, and verify the bearer session.
// Required: BASE_URL points at the gateway; TENANT defaults to t1.
// Optional: VUS and DURATION shape the constant-VU scenario.
// Threshold: failed HTTP requests < 1%, checks > 99%, login p95 < 500 ms,
// login p99 < 1000 ms.
// Usage: BASE_URL=http://127.0.0.1:8080 TENANT=t1 k6 run login.js.
// Scale: run with VUS=100, then 500, then 1000 in isolated environments.
// Data: every iteration creates a user; use a disposable database.
// Rate limits: raise GATEWAY_RATE_* for load runs, not for production.
// Output: request tags separate register, login, and session verification.
// Cleanup: reset the disposable schemas after the run.
// Graceful stop: the constant-VU scenario allows 30s for in-flight iterations.

const baseURL = (__ENV.BASE_URL || 'http://127.0.0.1:8080').replace(/\/$/, '');
const tenant = __ENV.TENANT || 't1';
const password = __ENV.LOAD_TEST_PASSWORD || 'Str0ng!Passw0rd';
const runID = Date.now().toString(36);
const vus = Number(__ENV.VUS || 10);
const duration = __ENV.DURATION || '30s';

export const options = {
  scenarios: {
    login: { executor: 'constant-vus', vus, duration, gracefulStop: '30s' },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    checks: ['rate>0.99'],
    'http_req_duration{flow:login}': ['p(95)<500', 'p(99)<1000'],
  },
};

function uniqueUsername() {
  return ('u' + runID + __VU.toString(36) + __ITER.toString(36)).slice(0, 20);
}

export default function () {
  const username = uniqueUsername();
  const headers = { 'Content-Type': 'application/json' };
  const registered = http.post(`${baseURL}/v1/auth/register`, JSON.stringify({
    tenant_id: tenant,
    username,
    password,
  }), { headers, tags: { flow: 'login', step: 'register' } });
  const registerOK = check(registered, {
    'register created or already exists': (res) => res.status === 201 || res.status === 409,
  });
  if (!registerOK) {
    return;
  }

  const loggedIn = http.post(`${baseURL}/v1/auth/login`, JSON.stringify({
    tenant_id: tenant,
    username,
    password,
  }), { headers, tags: { flow: 'login', step: 'login' } });
  const loginOK = check(loggedIn, {
    'login returns 200': (res) => res.status === 200,
    'login returns bearer token': (res) => res.status === 200 && Boolean(res.json('data.access_token')),
  });
  if (!loginOK) {
    return;
  }

  const token = loggedIn.json('data.access_token');
  const me = http.get(`${baseURL}/v1/me`, {
    headers: { Authorization: `Bearer ${token}` },
    tags: { flow: 'login', step: 'me' },
  });
  check(me, {
    'session verified by /v1/me': (res) => res.status === 200 && res.json('data.id') !== undefined,
  });
  sleep(Number(__ENV.SLEEP_SECONDS || 1));
}
