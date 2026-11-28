import http from 'k6/http';
import { check, sleep } from 'k6';

// Purpose: exercise lobby, profile, wallet, transaction, order, and bet reads.
// Required: BASE_URL, TOKEN, TENANT, and WALLET_ID for an owned ledger wallet.
// TOKEN must belong to TENANT; WALLET_ID comes from public.ledger_accounts.
// Threshold: failed HTTP requests < 1%, checks > 99%, read p95 < 300 ms.
// Usage: TOKEN=... WALLET_ID=1 k6 run read_flow.js.
// Scale: use VUS=100, 500, and 1000 as separate ramp steps.
// Data: reads only; seed orders and bets beforehand for realistic page sizes.
// Pagination: requests use limit=20 and exercise the first cursor page.
// Tags: each endpoint family is separable in k6 summaries.
// Safety: use a non-production account because wallet history is sensitive.
// Cleanup: revoke the load-test token and remove disposable data afterward.

const baseURL = (__ENV.BASE_URL || 'http://127.0.0.1:8080').replace(/\/$/, '');
const token = __ENV.TOKEN;
const tenant = __ENV.TENANT || 't1';
const walletID = __ENV.WALLET_ID;
const vus = Number(__ENV.VUS || 10);
const duration = __ENV.DURATION || '30s';

if (!token) {
  throw new Error('TOKEN is required');
}
if (!/^[1-9][0-9]*$/.test(walletID || '')) {
  throw new Error('WALLET_ID must be a positive ledger account id');
}

export const options = {
  scenarios: {
    read: { executor: 'constant-vus', vus, duration },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    checks: ['rate>0.99'],
    'http_req_duration{flow:read}': ['p(95)<300'],
  },
};

const headers = { Authorization: `Bearer ${token}` };

function read(path, step) {
  return http.get(`${baseURL}${path}`, {
    headers,
    tags: { flow: 'read', tenant, step },
  });
}

export default function () {
  const requests = [
    ['/v1/banners', 'banners'],
    ['/v1/categories', 'categories'],
    ['/v1/games?limit=20', 'games'],
    ['/v1/games/recent', 'recent_games'],
    ['/v1/me', 'me'],
    ['/v1/wallets', 'wallets'],
    [`/v1/wallets/${walletID}/transactions?limit=20`, 'transactions'],
    ['/v1/deposits?limit=20', 'deposits'],
    ['/v1/withdrawals?limit=20', 'withdrawals'],
    ['/v1/bets?limit=20', 'bets'],
  ];
  for (const [path, step] of requests) {
    const response = read(path, step);
    if (!check(response, {
      [`${step} returns 200`]: (res) => res.status === 200,
      [`${step} has data envelope`]: (res) => res.status === 200 && res.json('data') !== undefined,
    })) {
      return;
    }
  }
  sleep(Number(__ENV.SLEEP_SECONDS || 1));
}
