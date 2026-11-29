import http from 'k6/http';
import { check, sleep } from 'k6';
import { loadUserPool } from './lib/users.js';
import { validatePool } from './lib/user_pool.js';

// Purpose: exercise lobby, profile, wallet, transaction, order, and bet reads.
// Required: BASE_URL, TENANT, and one distinct token per VU. Tokens must belong
// to TENANT. Provide TOKENS_FILE (newline-delimited, first choice), TOKENS
// (comma/newline-delimited, second choice), or legacy TOKEN (single token).
// Wallets: WALLET_IDS accepts comma/newline-delimited public.ledger_accounts
// IDs mapped to VUs in order; legacy WALLET_ID supplies one ID. Without either,
// only the transactions endpoint is skipped. Extra entries wrap by VU.
// Token count: VUS cannot exceed the token count; use unique accounts for scale.
// Threshold: failed HTTP requests < 1%, checks > 99%, read p95 < 300 ms,
// read p99 < 600 ms.
// Usage: TOKENS_FILE=tokens.txt WALLET_IDS=1,2 k6 run read_flow.js.
// Scale: use VUS=100, 500, and 1000 as separate ramp steps with matching tokens.
// Graceful stop: the constant-VU scenario allows 30s for in-flight iterations.
// Data: reads only; seed orders and bets beforehand for realistic page sizes.
// Pagination: requests use limit=20 and exercise the first cursor page.
// Tags: each endpoint family is separable in k6 summaries.
// Safety: use a non-production account because wallet history is sensitive.
// Cleanup: revoke the load-test token and remove disposable data afterward.

const baseURL = (__ENV.BASE_URL || 'http://127.0.0.1:8080').replace(/\/$/, '');
const tenant = __ENV.TENANT || 't1';
const vus = Number(__ENV.VUS || 10);
const duration = __ENV.DURATION || '30s';
const userPool = loadUserPool();
const wallets = userPool.wallets;

validatePool(userPool.tokens, vus, false);
if (wallets.some((wallet) => !/^[1-9][0-9]*$/.test(wallet))) {
  throw new Error('Wallet IDs must be positive ledger account ids');
}

export const options = {
  scenarios: {
    read: { executor: 'constant-vus', vus, duration, gracefulStop: '30s' },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    checks: ['rate>0.99'],
    'http_req_duration{flow:read}': ['p(95)<300', 'p(99)<600'],
  },
};

function read(path, step, token) {
  return http.get(`${baseURL}${path}`, {
    headers: { Authorization: `Bearer ${token}` },
    tags: { flow: 'read', tenant, step },
  });
}

export default function () {
  const token = userPool.tokenForVU(__VU);
  const walletID = userPool.walletForVU(__VU);
  const requests = [
    ['/v1/banners', 'banners'],
    ['/v1/categories', 'categories'],
    ['/v1/games?limit=20', 'games'],
    ['/v1/games/recent', 'recent_games'],
    ['/v1/me', 'me'],
    ['/v1/wallets', 'wallets'],
  ];
  if (walletID !== undefined) {
    requests.push([`/v1/wallets/${walletID}/transactions?limit=20`, 'transactions']);
  }
  requests.push(
    ['/v1/deposits?limit=20', 'deposits'],
    ['/v1/withdrawals?limit=20', 'withdrawals'],
    ['/v1/bets?limit=20', 'bets'],
  );
  for (const [path, step] of requests) {
    const response = read(path, step, token);
    if (!check(response, {
      [`${step} returns 200`]: (res) => res.status === 200,
      [`${step} has data envelope`]: (res) => res.status === 200 && res.json('data') !== undefined,
    })) {
      return;
    }
  }
  sleep(Number(__ENV.SLEEP_SECONDS || 1));
}
