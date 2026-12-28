// The one-line call identity of an approver row. The server sends the
// redacted tool identity as an object (SummaryView: tool, app, tool_name),
// and machineText keeps the exact wire identity.

export type SummaryView = { tool?: string; app?: string; tool_name?: string };

// machineText is the exact wire identity, "mcp.call midpoint:request_role",
// the string the console, Slack and the audit record all speak.
export function machineText(s: SummaryView | null | undefined): string {
  if (!s || !s.tool) return "";
  if (s.app && s.tool_name) return s.tool + " " + s.app + ":" + s.tool_name;
  if (s.tool_name) return s.tool + " " + s.tool_name;
  return s.tool;
}
