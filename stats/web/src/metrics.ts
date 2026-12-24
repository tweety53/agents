// metrics.ts reads the run-telemetry metrics bag out of StageRunDTO.metrics.
// **Every reader returns `null` for an absent key, a JSON `null` or a wrong
// JSON type -- never `0` or a coerced value**: a run with wall-clock time but
// no token metrics reads as "unavailable", not a measured zero.
// Token figures live under one nested `tokens` object; other keys are top-level.

/** Narrows an arbitrary JSON value to a plain object, or null if it isn't one. */
export function asObject(value: unknown): Record<string, unknown> | null {
  if (value === null || value === undefined || typeof value !== "object" || Array.isArray(value)) {
    return null;
  }
  return value as Record<string, unknown>;
}

function readNumberKey(obj: Record<string, unknown> | null, key: string): number | null {
  if (!obj) return null;
  const v = obj[key];
  if (v === null || v === undefined || typeof v !== "number") return null;
  return v;
}

function readStringKey(obj: Record<string, unknown> | null, key: string): string | null {
  if (!obj) return null;
  const v = obj[key];
  if (v === null || v === undefined || typeof v !== "string") return null;
  return v;
}

function tokensObject(bag: unknown): Record<string, unknown> | null {
  const obj = asObject(bag);
  if (!obj) return null;
  return asObject(obj.tokens);
}

/**
 * `tokens.<bucketKey>` as an object, or null if absent or malformed.
 * `internal/harvest.TokenDelta` writes both buckets as objects, never flat
 * numbers.
 */
function bucketObject(bag: unknown, bucketKey: "main" | "sidechain"): Record<string, unknown> | null {
  const tokens = tokensObject(bag);
  if (!tokens) return null;
  return asObject(tokens[bucketKey]);
}

/**
 * Sums one field across the `main` and `sidechain` buckets. Null when neither
 * carries it (absence is never zero); a field on one bucket sums to that value.
 */
function readSummedBucketField(bag: unknown, key: string): number | null {
  const main = readNumberKey(bucketObject(bag, "main"), key);
  const sidechain = readNumberKey(bucketObject(bag, "sidechain"), key);
  if (main === null && sidechain === null) return null;
  return (main ?? 0) + (sidechain ?? 0);
}

// The fields of internal/harvest.Bucket that make one bucket's grand total.
// CacheCreation5m, CacheCreation1h and CacheCreationUnknown are excluded: the
// collapsed CacheCreation already includes them, so adding them double-counts.
const BUCKET_TOTAL_FIELDS = ["input", "output", "cache_creation", "cache_read", "thinking"];

/**
 * One bucket's (`main` or `sidechain`) grand total across all token kinds, or
 * null when it holds no number (absence is never zero).
 */
function readBucketTotal(bag: unknown, bucketKey: "main" | "sidechain"): number | null {
  const bucket = bucketObject(bag, bucketKey);
  if (!bucket) return null;
  let sum = 0;
  let any = false;
  for (const field of BUCKET_TOTAL_FIELDS) {
    const v = readNumberKey(bucket, field);
    if (v !== null) {
      sum += v;
      any = true;
    }
  }
  return any ? sum : null;
}

/** `cost_usd`, computed from pricing at write time. */
export function readCostUsd(bag: unknown): number | null {
  return readNumberKey(asObject(bag), "cost_usd");
}

/**
 * The distinct models a stage run used, sorted: the keys of the `models` bucket
 * (`models.<model>.tokens`), not a top-level `model` scalar, since a run can use
 * several. Null, never an empty array, when there is none.
 */
export function readModels(bag: unknown): string[] | null {
  const obj = asObject(bag);
  if (!obj) return null;
  const models = asObject(obj.models);
  if (!models) return null;
  const keys = Object.keys(models);
  if (keys.length === 0) return null;
  return keys.sort();
}

/** The models the main thread itself ran on -- the `models` keys whose `tokens.main` holds any token -- sorted; null when none did. A subagent's model is left out: it is its own row. */
export function readMainModels(bag: unknown): string[] | null {
  const models = asObject(asObject(bag)?.models);
  if (!models) return null;
  const keys = Object.keys(models).filter((k) => {
    const main = asObject(asObject(asObject(models[k])?.tokens)?.main);
    return main !== null && main !== undefined && Object.values(main).some((v) => typeof v === "number" && v > 0);
  });
  return keys.length ? keys.sort() : null;
}

/** `effort`, from the transcript's `effort`. */
export function readEffort(bag: unknown): string | null {
  return readStringKey(asObject(bag), "effort");
}

/** A dispatch bucket's most-served name under `signals.<key>` counts; ties go to the first name. */
function readMostServed(bucket: unknown, key: string): string | null {
  const served = asObject(asObject(asObject(bucket)?.signals)?.[key]);
  if (!served) return null;
  let best: string | null = null;
  let bestCount = -Infinity;
  for (const [name, count] of Object.entries(served).sort(([a], [b]) => a.localeCompare(b))) {
    if (typeof count === "number" && count > bestCount) {
      best = name;
      bestCount = count;
    }
  }
  return best;
}

/** A dispatch bucket's most-served effort, from its `signals.served_efforts` counts. */
export function readServedEffort(bucket: unknown): string | null {
  return readMostServed(bucket, "served_efforts");
}

/** A dispatch bucket's most-served exact model, from its `signals.served_models` counts. */
export function readServedModel(bucket: unknown): string | null {
  return readMostServed(bucket, "served_models");
}

/**
 * `input`, summed across `tokens.main` and `tokens.sidechain`, which are
 * objects: there is no flat `tokens.input` scalar.
 */
export function readInputTokens(bag: unknown): number | null {
  return readSummedBucketField(bag, "input");
}

/** Every input token the model read -- uncached, cache reads and cache writes -- or null when `input` is unmeasured. */
export function readTotalInputTokens(bag: unknown): number | null {
  const input = readInputTokens(bag);
  if (input === null) return null;
  return input + (readCacheReadTokens(bag) ?? 0) + (readCacheCreationTokens(bag) ?? 0);
}

/** `cache_read`, summed across `tokens.main` and `tokens.sidechain`. */
export function readCacheReadTokens(bag: unknown): number | null {
  return readSummedBucketField(bag, "cache_read");
}

/** `cache_creation`, summed across `tokens.main` and `tokens.sidechain`. */
export function readCacheCreationTokens(bag: unknown): number | null {
  return readSummedBucketField(bag, "cache_creation");
}

/**
 * `tokens.main`'s grand total over its fields (it is an object, not a number).
 */
export function readMainTokens(bag: unknown): number | null {
  return readBucketTotal(bag, "main");
}

/** `tokens.sidechain`'s own grand total -- readMainTokens's counterpart. */
export function readSidechainTokens(bag: unknown): number | null {
  return readBucketTotal(bag, "sidechain");
}
