// projectLabel derives a project's display name from its key, which is
// `<main checkout basename>-<first 8 hex of sha1 of its absolute path>`.
// It strips only that exact suffix (end-anchored, lowercase hex, eight chars);
// any other input comes back unchanged rather than losing a trailing segment.
const PROJECT_KEY_SUFFIX = /-[0-9a-f]{8}$/;

export function projectLabel(key: string): string {
  return key.replace(PROJECT_KEY_SUFFIX, "");
}
