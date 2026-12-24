/** The `projects.groups` setting as a record (a malformed value is no groups). */
export function groupsOf(v: unknown): Record<string, string[]> {
  if (!v || typeof v !== 'object' || Array.isArray(v)) return {}
  const out: Record<string, string[]> = {}
  for (const [name, repos] of Object.entries(v)) if (Array.isArray(repos)) out[name] = repos.filter((r): r is string => typeof r === 'string' && r !== '')
  return out
}
