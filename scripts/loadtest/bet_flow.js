import http from 'k6/http';
import { check, sleep } from 'k6';
import { loadUserPool } from './lib/users.js';
import { validatePool } from './lib/user_pool.js';

// Purpose: place an idempotent bet with a per-VU token and poll its terminal state.
// Required: BASE_URL, TENANT, and one distinct funded disposable token per VU.
// Tokens must belong to TENANT. Provide TOKENS_FILE (newline-delimited, first
// choice), TOKENS (comma/newline-delimited, second choice), or legacy TOKEN
// (single token, suitable for one VU). Token count must be at least VUS.
// Table defaults: TABLE_ID=table-load, GAME_ID=dice.sicbo, CURRENCY=CNY.
// Bet defaults: BET_AMOUNT_MINOR=100, ODDS=2.00, BET_TYPE=main.selection.
// Selection defaults to big; override SELECTION for the seeded game contract.
// Threshold: failed HTTP requests < 1%, checks > 99%, bet place p95 < 800 ms,
// bet place p99 < 1500 ms.
// Polling: POLL_MAX defaults to 10 and POLL_INTERVAL_MS defaults to 1000.
// Usage: BASE_URL=... TOKENS_FILE=tokens.txt TENANT=t1 k6 run bet_flow.js.
// Prerequisite: run gamed so OPEN rounds advance and settle during the test.
// Scale: use VUS=100/500/1000 only with matching tokens, ledger, and PostgreSQL capacity.
// Safety: each iteration uses a unique Idempotency-Key and real ledger postings.
// Graceful stop: the constant-VU scenario allows 30s for in-flight iterations.

const baseURL = (__ENV.BASE_URL || 'http://127.0.0.1:8080').replace(/\/$/, '');
const tenant = __ENV.TENANT || 't1';
const tableID = __ENV.TABLE_ID || 'table-load';
const gameID = __ENV.GAME_ID || 'dice.sicbo';
const currency = __ENV.CURRENCY || 'CNY';
const amount = Number(__ENV.BET_AMOUNT_MINOR || 100);
const odds = __ENV.ODDS || '2.00';
const betType = __ENV.BET_TYPE || 'main.selection';
const selection = __ENV.SELECTION || 'big';
const pollMax = Number(__ENV.POLL_MAX || 10);
const pollInterval = Number(__ENV.POLL_INTERVAL_MS || 1000);
const runID = `${Date.now().toString(36)}-${__ENV.LOAD_TEST_ID || 'local'}`;
const vus = Number(__ENV.VUS || 10);
const duration = __ENV.DURATION || '30s';

const userPool = loadUserPool();
validatePool(userPool.tokens, vus, false);

if (!Number.isInteger(amount) || amount <= 0 || pollMax < 1 || pollInterval < 0) {
  throw new Error('BET_AMOUNT_MINOR and POLL_MAX must be positive integers; POLL_INTERVAL_MS must be non-negative');
}

export const options = {
  scenarios: {
    bet: { executor: 'constant-vus', vus, duration, gracefulStop: '30s' },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    checks: ['rate>0.99'],
    'http_req_duration{flow:bet,step:place}': ['p(95)<800', 'p(99)<1500'],
  },
};

export default function () {
  const token = userPool.tokenForVU(__VU);
  const authHeaders = {
    Authorization: `Bearer ${token}`,
    'Content-Type': 'application/json',
  };
  const current = http.get(`${baseURL}/v1/tables/${encodeURIComponent(tableID)}/rounds/current`, {
    headers: authHeaders,
    tags: { flow: 'bet', tenant, step: 'current_round' },
  });
  const currentOK = check(current, {
    'current round returns 200': (res) => res.status === 200,
    'current round is open': (res) => res.status === 200 && res.json('data.status_text') === 'OPEN',
  });
  if (!currentOK) {
    return;
  }

  const roundID = current.json('data.id');
  const idempotencyKey = `${runID}-${__VU}-${__ITER}`.slice(0, 128);
  const placed = http.post(`${baseURL}/v1/bets`, JSON.stringify({
    round_id: roundID,
    game_id: gameID,
    table_id: tableID,
    bet_type: betType,
    selection,
    amount_minor: amount,
    currency,
    odds,
  }), {
    headers: { ...authHeaders, 'Idempotency-Key': idempotencyKey },
    tags: { flow: 'bet', tenant, step: 'place' },
  });
  const placeOK = check(placed, {
    'bet returns 201': (res) => res.status === 201,
    'bet returns id': (res) => res.status === 201 && Boolean(res.json('data.bet_id')),
  });
  if (!placeOK) {
    return;
  }

  const betID = placed.json('data.bet_id');
  const terminal = new Set(['SETTLED', 'REJECTED', 'CANCELLED', 'REVERSED']);
  let reachedTerminal = false;
  for (let poll = 0; poll < pollMax; poll += 1) {
    const bet = http.get(`${baseURL}/v1/bets/${encodeURIComponent(betID)}`, {
      headers: authHeaders,
      tags: { flow: 'bet', tenant, step: 'poll' },
    });
    const pollOK = check(bet, {
      'bet poll returns 200': (res) => res.status === 200,
    });
    if (!pollOK) {
      return;
    }
    if (terminal.has(bet.json('data.status_text'))) {
      reachedTerminal = true;
      break;
    }
    sleep(pollInterval / 1000);
  }
  check(null, {
    'bet reached terminal state': () => reachedTerminal,
  });
  sleep(Number(__ENV.SLEEP_SECONDS || 1));
}
