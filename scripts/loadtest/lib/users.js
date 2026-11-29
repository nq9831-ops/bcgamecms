import { open } from 'k6';
import {
  parseTokenText,
  parseList,
  tokenForVU,
  walletForVU,
} from './user_pool.js';

let userPool;

export function loadUserPool() {
  if (userPool) {
    return userPool;
  }

  let tokens;
  if (__ENV.TOKENS_FILE) {
    let text;
    try {
      text = open(__ENV.TOKENS_FILE);
    } catch (error) {
      throw new Error(`Unable to read TOKENS_FILE: ${error.message}`);
    }
    tokens = parseTokenText(text);
  } else if (__ENV.TOKENS) {
    tokens = parseTokenText(__ENV.TOKENS);
  } else if (__ENV.TOKEN) {
    tokens = parseTokenText(__ENV.TOKEN);
  } else {
    tokens = [];
  }

  let wallets = [];
  if (__ENV.WALLET_IDS !== undefined) {
    wallets = parseList(__ENV.WALLET_IDS);
  } else if (__ENV.WALLET_ID && __ENV.WALLET_ID.trim()) {
    wallets = [__ENV.WALLET_ID.trim()];
  }

  userPool = { tokens, wallets, tokenForVU, walletForVU };
  return userPool;
}
