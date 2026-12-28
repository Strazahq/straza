// Home of the self-service page: what the person has to do, one section for
// each kind of it, and one line when there is nothing.
import { ServerIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { type SelfState, deviceWork, useSelf } from "./context";
import { type CredentialRow, cannotCall, needing, rank } from "./credential-rows";
import { AccountChip } from "./credential-table";
import { NoDeviceRow } from "./device-rows";
import { Calm, List, NAME, Row, SUB, Section, Tile, Unread } from "./list";
import { RequestsTab } from "./requests-tab";
import { navigate } from "./router";
import { WaitingHere } from "./waiting-here";
import * as W from "./words";

export function HomeTab() {
  const ctx = useSelf();
  const { waiting, servers, readServers } = ctx;
  const problems = Array.isArray(servers) ? needing(servers) : [];
  const device = deviceWork(ctx);
  // Nothing to do is said of what was read, and of nothing else.
  const calm = Array.isArray(waiting) && waiting.length === 0 && Array.isArray(servers) && problems.length === 0 && device === "none";
  return (
    // A part with nothing in it leaves no gap.
    <div className="flex flex-col gap-7 [&>:empty]:hidden" data-home>
      <RequestsTab home />
      {servers === "error" && <Unread text={W.SERVERS_UNREAD} onRetry={readServers} />}
      {problems.length > 0 && (
        <Section title={W.TAB_LABEL.servers} count={problems.length} data-section="servers">
          <List>{problems.map((b) => <ServerRow key={b.app} app={b.app} cannot={cannotCall(b, servers as CredentialRow[])} rows={servers as CredentialRow[]} />)}</List>
        </Section>
      )}
      <DeviceSection {...ctx} work={device} />
      {calm && <Calm>{W.NOTHING_TO_DO}</Calm>}
    </div>
  );
}

// ServerRow is one server that somebody cannot call. The chip is of the first
// account that waits for the person, theirs before an agent's.
function ServerRow({ app, cannot, rows }: { app: string; cannot: CredentialRow[]; rows: CredentialRow[] }) {
  const first = cannot.find((r) => rank(r, rows) === 0)!;
  const said = W.cannotCall(cannot.some((r) => !r.who), cannot.flatMap((r) => (r.who ? [r.who] : [])));
  return (
    <Row
      data-problem={app}
      tile={<Tile icon={ServerIcon} tone="warn" />}
      name={<span className={NAME} title={app}>{app}</span>}
      sub={<span className={SUB} title={said} data-cannot-call>{said}</span>}
      state={<AccountChip row={first} rows={rows} />}
      act={<Button variant="outline" size="sm" aria-label={W.OPEN + " " + app} onClick={() => navigate("servers", false)}>{W.OPEN}</Button>}
    />
  );
}

// DeviceSection is there for a person who cannot approve yet: with nothing
// set up, or with this browser waiting to be allowed on their phone.
function DeviceSection({ work, ...ctx }: SelfState & { work: ReturnType<typeof deviceWork> }) {
  if (work === "unread") {
    return ctx.self === "error"
      ? <Unread text={W.ELIGIBILITY_UNREAD} onRetry={() => void ctx.refreshSelf()} />
      : <Unread text={W.DEVICES_UNREAD} onRetry={ctx.devices.reread} />;
  }
  if (work !== "missing" && work !== "waiting") return null;
  return (
    <Section title={W.TAB_LABEL.devices} data-section="devices">
      <List>{ctx.pendingHere ? <WaitingHere rec={ctx.pendingHere} devices={ctx.devices} /> : <NoDeviceRow {...ctx} />}</List>
    </Section>
  );
}
