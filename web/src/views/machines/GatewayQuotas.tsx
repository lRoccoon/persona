// The Resources page's gateway quotas (#29464, docs/integrations/launchers.md "Quota"): what each key may still spend at
// its gateway, every gateway the launchers reach in one list from GET /api/v1/launchers/quotas. The hub reads them
// (a quota extension each, a minute's cache) and merges the launchers that share a gateway and a key; this draws each
// as the launcher page draws its quota (settings/LauncherQuota.tsx), with the launchers it serves and when it was read.
// A launcher that could not be read says why. Nothing from a hub without the route (404) or with no gateway to read.
// Read when the page opens, each minute while it is in front.
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { api, ApiError, pastHub } from "../../lib/api";
import { ago } from "../../lib/format";
import { gatewayName, type LauncherQuota } from "../../lib/quota";
import { documentPage, visiblePoll } from "../../lib/visible-poll";
import { Icon } from "../../ui/icons";
import { QuotaReport } from "../settings/LauncherQuota";

/** One entry of GET /api/v1/launchers/quotas: a gateway and key with its report, or a launcher that could not be read. */
export interface GatewayQuota {
  launchers: { name: string; display_name?: string }[];
  machine?: string;
  checked_at: string;
  quota?: LauncherQuota;
  error?: string;
}

/** The list, read now and each minute while the page is in front; null until the first answer and from a hub without
 *  the route. */
function useGatewayQuotas(): GatewayQuota[] | null {
  const [list, setList] = useState<GatewayQuota[] | null>(null);
  useEffect(() => {
    let live = true;
    let gone = false; // a hub without the route: asked no more
    const read = () => {
      if (gone) return Promise.resolve();
      // the hub reads each gateway for up to 45 s (assistant/models/models_quota_list.go)
      return api<{ gateways?: GatewayQuota[] }>("/launchers/quotas", { timeout: pastHub(45_000) }).then(
        (r) => live && setList(r?.gateways ?? []),
        (e) => {
          if (e instanceof ApiError && e.status === 404) {
            gone = true;
            if (live) setList(null);
          }
        },
      );
    };
    const stop = visiblePoll(read, 60_000, documentPage);
    return () => {
      live = false;
      stop();
    };
  }, []);
  return list;
}

const launcherNames = (g: GatewayQuota) =>
  [...new Set(g.launchers.map((l) => l.display_name || l.name).filter(Boolean))].join(t("machines.res_list_separator"));

export function GatewayQuotas() {
  const list = useGatewayQuotas();
  if (!list?.length) return null;
  const seenKeys = new Map<string, number>();
  return (
    <section data-gateway-quotas>
      <div className="rs-section">
        <h2>{t("machines.res_gateway_quotas")}</h2>
      </div>
      <div className="rs-gateways">
        {list.map((g) => {
          const baseKey = g.quota ? `${g.quota.gateway}\u0000${g.quota.key_name ?? ""}\u0000${g.launchers[0]?.name}` : `\u0000${g.launchers[0]?.name}`;
          const count = seenKeys.get(baseKey) ?? 0;
          seenKeys.set(baseKey, count + 1);
          const key = count === 0 ? baseKey : `${baseKey}\u0000${count}`;
          return (
            <div key={key} className="rs-gateway" data-gateway={g.quota?.gateway ?? ""} data-gateway-failed={g.error ? true : undefined}>
              <div className="rs-gateway-head">
                <Icon name="hub" size={14} className="shrink-0 text-ink-3" />
                <span className="rs-name">{g.quota ? gatewayName(g.quota) : launcherNames(g)}</span>
                {g.quota?.key_name && <span className="rs-account-label" title={g.quota.key_name}>{g.quota.key_name}</span>}
                <span className="rs-meta">{ago(g.checked_at)}</span>
              </div>
              {g.quota && <div className="rs-gateway-for" title={launcherNames(g)}>{t("machines.res_gateway_for", { launchers: launcherNames(g) })}</div>}
              {g.quota ? (
                <div className="divide-y divide-line">
                  <QuotaReport q={g.quota} />
                </div>
              ) : (
                <p className="rs-gateway-error">{g.error}</p>
              )}
            </div>
          );
        })}
      </div>
    </section>
  );
}
