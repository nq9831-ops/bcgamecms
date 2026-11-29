export function parseTokenText(text) {
  const tokens = (typeof text === 'string' ? text : '')
    .split(/[,\r\n]+/)
    .map((line) => line.trim())
    .filter((line) => line !== '' && !line.startsWith('#'));
  if (tokens.length === 0) {
    throw new Error('At least one token is required');
  }
  return tokens;
}

export function parseList(value) {
  return (typeof value === 'string' ? value : '')
    .split(/[,\r\n]+/)
    .map((item) => item.trim())
    .filter((item) => item !== '');
}

export function tokenForVU(tokens, vu) {
  if (tokens.length === 0) {
    throw new Error('At least one token is required');
  }
  return tokens[(vu - 1) % tokens.length];
}

export function walletForVU(wallets, vu) {
  if (wallets.length === 0) {
    return undefined;
  }
  return wallets[(vu - 1) % wallets.length];
}

export function validatePool(tokens, vus, allowReuse) {
  if (!Array.isArray(tokens) || tokens.length === 0) {
    throw new Error('At least one token is required');
  }
  if (!Number.isInteger(vus) || vus <= 0) {
    throw new Error('VUS must be a positive integer');
  }
  if (!allowReuse && new Set(tokens).size !== tokens.length) {
    throw new Error('Tokens must be distinct when reuse is disabled');
  }
  if (!allowReuse && tokens.length < vus) {
    throw new Error(`Provide at least ${vus} tokens for ${vus} VUs; received ${tokens.length}`);
  }
}
