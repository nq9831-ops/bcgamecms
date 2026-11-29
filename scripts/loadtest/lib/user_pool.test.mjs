import test from 'node:test';
import assert from 'node:assert/strict';
import {
  parseTokenText,
  parseList,
  tokenForVU,
  walletForVU,
  validatePool,
} from './user_pool.js';

test('parseTokenText trims tokens and ignores blank lines and comments', () => {
  assert.deepEqual(
    parseTokenText('  token-a  \n\n  # disabled token\n token-b\r\n\t# another comment\r\n token-c '),
    ['token-a', 'token-b', 'token-c'],
  );
});

test('parseTokenText accepts comma and newline separators while ignoring blank entries and comments', () => {
  assert.deepEqual(
    parseTokenText(' token-a, token-b\r\n\n  # disabled token\n , token-c,\t# another comment\r\n token-d '),
    ['token-a', 'token-b', 'token-c', 'token-d'],
  );
});

test('parseTokenText rejects text without tokens', () => {
  assert.throws(() => parseTokenText(' \n # only a comment\n\t'), /token/i);
});

test('parseList accepts comma and newline separators while dropping empty values', () => {
  assert.deepEqual(parseList(' 11, ,22\n33\r\n, 44 '), ['11', '22', '33', '44']);
});

test('parseList returns an empty array when no values are supplied', () => {
  assert.deepEqual(parseList(''), []);
  assert.deepEqual(parseList(' , \n, '), []);
  assert.deepEqual(parseList(undefined), []);
});

test('tokenForVU selects tokens stably in one-based VU order and wraps', () => {
  const tokens = ['token-a', 'token-b'];
  assert.equal(tokenForVU(tokens, 1), 'token-a');
  assert.equal(tokenForVU(tokens, 2), 'token-b');
  assert.equal(tokenForVU(tokens, 3), 'token-a');
  assert.equal(tokenForVU(tokens, 8), 'token-b');
});

test('tokenForVU rejects an empty pool', () => {
  assert.throws(() => tokenForVU([], 1), /token/i);
});

test('walletForVU selects wallets stably in one-based VU order and wraps', () => {
  const wallets = ['11', '22'];
  assert.equal(walletForVU(wallets, 1), '11');
  assert.equal(walletForVU(wallets, 2), '22');
  assert.equal(walletForVU(wallets, 3), '11');
  assert.equal(walletForVU(wallets, 6), '22');
});

test('walletForVU returns undefined when no wallets are configured', () => {
  assert.equal(walletForVU([], 1), undefined);
});

test('validatePool accepts a distinct token for every VU', () => {
  assert.doesNotThrow(() => validatePool(['a', 'b', 'c'], 3, false));
  assert.doesNotThrow(() => validatePool(['a', 'b', 'c'], 2, false));
});

test('validatePool rejects fewer tokens than VUs unless reuse is allowed', () => {
  assert.throws(() => validatePool(['a', 'b'], 3, false), /token/i);
  assert.doesNotThrow(() => validatePool(['a', 'b'], 3, true));
});

test('validatePool rejects duplicate token values when reuse is disabled', () => {
  assert.throws(() => validatePool(['a', 'b', 'a'], 3, false), /distinct/i);
  assert.throws(() => validatePool(['a', 'a'], 1, false), /distinct/i);
});

test('validatePool allows duplicate token values when reuse is explicitly enabled', () => {
  assert.doesNotThrow(() => validatePool(['a', 'a'], 2, true));
  assert.doesNotThrow(() => validatePool(['a', 'a'], 3, true));
});

test('validatePool rejects an empty token pool even when reuse is allowed', () => {
  assert.throws(() => validatePool([], 1, false), /token/i);
  assert.throws(() => validatePool([], 1, true), /token/i);
});

test('validatePool rejects non-positive VU counts', () => {
  assert.throws(() => validatePool(['a'], 0, false), /vu/i);
  assert.throws(() => validatePool(['a'], -1, true), /vu/i);
});
