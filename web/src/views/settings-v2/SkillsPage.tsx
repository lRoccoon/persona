// Settings v2 Skills page (#24153):
// Unified 3-card view with 1:1 <Group title> right-rail TOC registration:
// 1. Active CLI Skills (anchor="cli-skills"): live per-CLI observer backed by GET /api/v1/assistant/skills
//    (exact same source of truth as chat @skill) with dynamic CLI launcher switcher & inline detail inspection.
// 2. Persona Shared Skills (anchor="skills"): cross-CLI builtin/extension/ZIP-imported skills via SkillsGroup.
// 3. Saved / Prompts (anchor="saved-prompts"): cross-CLI, cross-device / prompt templates via SavedPrompts.
import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { runsAssistant } from "../../lib/assistant-chat";
import { canonicalLauncher } from "../../lib/assistant-models";
import { machineLaunchers } from "../../lib/launcher-models";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { providerTitle } from "../../lib/provider-names";
import type { MentionSkill, SkillCatalog } from "../../lib/skill-mentions";
import { useStore } from "../../lib/store";
import type { Launcher } from "../../lib/types";
import { Button, Loading } from "../../ui/atoms";
import { Tabs } from "../../ui/Tabs";
import { Icon } from "../../ui/icons";
import { ConfigurationManager } from "../settings/ConfigurationManager";
import { SavedPrompts } from "../settings/SavedPrompts";
import { Group, Pill, RowFailed, SettingsHint } from "../settings/SettingsParts";
import { SkillsGroup } from "../settings/Skills";

interface SkillsAssistantInfo {
  manager?: string;
  machine_id?: string;
  main_machine_id?: string;
  launcher?: string;
  cwd?: string;
}

interface CliSkillEntry extends MentionSkill {
  path?: string;
}

interface CliSkillCatalog extends Omit<SkillCatalog, "skills"> {
  skills: CliSkillEntry[];
}

interface LauncherOption {
  name: string;
  display_name?: string;
  agent?: string;
}

type SourceBucket = "workspace" | "user" | "builtin" | "other";

const SOURCE_ORDER: readonly SourceBucket[] = ["workspace", "user", "builtin", "other"];

function isSkillCapableLauncher(l: Launcher): boolean {
  if (runsAssistant(l)) return true;
  const agent = (l.agent_type || l.agent || "").toLowerCase();
  return agent === "agy" || l.name === "agy";
}

function classifySkillSource(rawSource: string): { bucket: SourceBucket; location?: string } {
  const trimmed = rawSource.trim();
  const sep = trimmed.indexOf(" · ");
  const head = (sep >= 0 ? trimmed.slice(0, sep) : trimmed).trim().toLowerCase();
  const location = sep >= 0 ? trimmed.slice(sep + 3).trim() : undefined;
  if (head === "project" || head === "repo" || head === "workspace" || head.startsWith("project")) {
    return { bucket: "workspace", location };
  }
  if (head === "user" || head === "mine" || head === "home") {
    return { bucket: "user", location };
  }
  if (head === "builtin" || head === "built-in" || head === "system" || head === "admin") {
    return { bucket: "builtin", location };
  }
  return { bucket: "other", location };
}

function sourceBucketLabel(bucket: SourceBucket): string {
  switch (bucket) {
    case "workspace":
      return t("settings-v2.skills_source_workspace");
    case "user":
      return t("settings-v2.skills_source_user");
    case "builtin":
      return t("settings-v2.skills_source_builtin");
    default:
      return t("settings-v2.skills_source_other");
  }
}

export interface SkillsPageProps {
  manager?: string;
}

export function SkillsPage({ manager }: SkillsPageProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  return (
    <ConfigurationManager manager={manager}>
      {(target) => <SkillsPageInner key={JSON.stringify([target, owner])} manager={target} />}
    </ConfigurationManager>
  );
}

function SkillsPageInner({ manager }: { manager: string }) {
  return (
    <div className="sv2-skills-page" data-sv2-skills-page="">
      <CliSkillsCard manager={manager} />
      <SkillsGroup
        manager={manager}
        title={t("settings-v2.skills_shared_title")}
        tocTitle={t("settings-v2.skills_shared_title")}
        intro={t("settings-v2.skills_shared_intro")}
      />
      <SavedPrompts />
    </div>
  );
}

// The launchers' tabs and the panel keep the ids the page has always used.
const SKILLS_IDS = { tab: (name: string) => `skills-cli-tab-${name}`, panel: (name: string) => `skills-cli-panel-${name}` };

function CliSkillsCard({ manager }: { manager: string }) {
  const machines = useStore((s) => s.machines);
  const [info, setInfo] = useState<SkillsAssistantInfo | null>(null);
  const [infoLoaded, setInfoLoaded] = useState(false);
  const [infoError, setInfoError] = useState("");
  const [launchers, setLaunchers] = useState<LauncherOption[]>([]);
  const [defaultLauncher, setDefaultLauncher] = useState("");
  const [activeLauncher, setActiveLauncher] = useState("");
  const [catalog, setCatalog] = useState<CliSkillCatalog | null>(null);
  const [skillsLoading, setSkillsLoading] = useState(false);
  const [skillsError, setSkillsError] = useState("");
  const [expandedId, setExpandedId] = useState<string | null>(null);
  const [reloadTick, setReloadTick] = useState(0);
  const infoAbort = useRef<AbortController | null>(null);
  const launchersAbort = useRef<AbortController | null>(null);
  const skillsAbort = useRef<AbortController | null>(null);

  const scopedApi: typeof api = useCallback(
    (path, init) =>
      api(path, {
        ...init,
        headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: manager },
      }),
    [manager],
  );

  // 1. Load assistant execution metadata (machine_id, default launcher, cwd).
  const loadInfo = useCallback(() => {
    infoAbort.current?.abort();
    const ac = new AbortController();
    infoAbort.current = ac;
    setInfoError("");
    scopedApi<SkillsAssistantInfo>("/assistant", { signal: ac.signal }).then(
      (r) => {
        if (ac.signal.aborted) return;
        setInfo(r);
        setInfoLoaded(true);
      },
      (e) => {
        if (ac.signal.aborted || isAbort(e)) return;
        setInfoError(errorText(e));
        setInfoLoaded(true);
      },
    );
  }, [scopedApi]);

  useEffect(() => {
    loadInfo();
    return () => infoAbort.current?.abort();
  }, [loadInfo]);

  const machineId = info?.machine_id || info?.main_machine_id || "";
  const machine = machines.find((m) => m.id === machineId);
  const machineName = machine?.name || machineId;
  const machineOffline = Boolean(machine && !machine.online);
  const infoDefaultLauncher = canonicalLauncher(info?.launcher?.trim() || "");

  // 2. Discover available CLI launchers on the assistant's machine.
  useEffect(() => {
    if (!infoLoaded) return;
    launchersAbort.current?.abort();
    if (!machineId) {
      const fallbackName = infoDefaultLauncher || "claude";
      setLaunchers([{ name: fallbackName }]);
      setDefaultLauncher(fallbackName);
      setActiveLauncher((cur) => cur || fallbackName);
      return;
    }

    const ac = new AbortController();
    launchersAbort.current = ac;

    machineLaunchers(machineId, { purpose: "assistant", manager, signal: ac.signal }).then(
      (res) => {
        if (ac.signal.aborted) return;
        const resolvedDefault = canonicalLauncher(res.default?.provider?.trim() || infoDefaultLauncher || "");
        const seen = new Set<string>();
        const opts: LauncherOption[] = [];
        for (const item of res.launchers ?? []) {
          if (!item.name || seen.has(item.name) || !isSkillCapableLauncher(item)) continue;
          seen.add(item.name);
          opts.push({ name: item.name, display_name: item.display_name, agent: item.agent_type || item.agent });
        }
        if (resolvedDefault && !seen.has(resolvedDefault)) {
          opts.unshift({ name: resolvedDefault });
          seen.add(resolvedDefault);
        }
        if (opts.length === 0) {
          opts.push({ name: resolvedDefault || "claude" });
        }
        const initial = (resolvedDefault && opts.some((o) => o.name === resolvedDefault)) ? resolvedDefault : opts[0].name;
        setLaunchers(opts);
        setDefaultLauncher(initial);
        setActiveLauncher((cur) => (cur && opts.some((o) => o.name === cur) ? cur : initial));
      },
      (e) => {
        if (ac.signal.aborted || isAbort(e)) return;
        const fallbackName = infoDefaultLauncher || "claude";
        setLaunchers([{ name: fallbackName }]);
        setDefaultLauncher(fallbackName);
        setActiveLauncher((cur) => cur || fallbackName);
      },
    );

    return () => ac.abort();
  }, [infoLoaded, infoDefaultLauncher, machineId, manager]);

  // 3. Query GET /api/v1/assistant/skills?machine_id=<machine>&launcher=<launcher>.
  useEffect(() => {
    if (!infoLoaded || !machineId || !activeLauncher) return;
    if (machineOffline) {
      skillsAbort.current?.abort();
      setCatalog(null);
      setSkillsLoading(false);
      setSkillsError("");
      return;
    }

    skillsAbort.current?.abort();
    const ac = new AbortController();
    skillsAbort.current = ac;
    setSkillsLoading(true);
    setSkillsError("");
    setExpandedId(null);

    const query = new URLSearchParams({ machine_id: machineId, launcher: activeLauncher });
    scopedApi<CliSkillCatalog>(`/assistant/skills?${query.toString()}`, { signal: ac.signal }).then(
      (res) => {
        if (ac.signal.aborted) return;
        if (res.catalog_version !== 1) {
          setCatalog(null);
          setSkillsError(t("settings-v2.skills_cli_unsupported"));
          setSkillsLoading(false);
          return;
        }
        setCatalog({ ...res, skills: res.skills ?? [] });
        setSkillsLoading(false);
      },
      (e) => {
        if (ac.signal.aborted || isAbort(e)) return;
        setCatalog(null);
        setSkillsError(errorText(e));
        setSkillsLoading(false);
      },
    );

    return () => ac.abort();
  }, [activeLauncher, infoLoaded, machineId, machineOffline, reloadTick, scopedApi]);

  const activeOption = useMemo(
    () => launchers.find((l) => l.name === activeLauncher) ?? (activeLauncher ? { name: activeLauncher } : null),
    [activeLauncher, launchers],
  );
  const activeLabel = activeOption ? providerTitle(activeOption) : activeLauncher;

  const groupedSkills = useMemo(() => {
    const skills = catalog?.skills ?? [];
    const byBucket = new Map<SourceBucket, { skill: CliSkillEntry; location?: string }[]>();
    for (const skill of skills) {
      const { bucket, location } = classifySkillSource(skill.source || "");
      const arr = byBucket.get(bucket) ?? [];
      arr.push({ skill, location });
      byBucket.set(bucket, arr);
    }
    return SOURCE_ORDER.filter((b) => (byBucket.get(b)?.length ?? 0) > 0).map((bucket) => ({
      bucket,
      label: sourceBucketLabel(bucket),
      items: byBucket.get(bucket)!,
    }));
  }, [catalog]);

  const totalCount = catalog?.skills.length ?? 0;

  return (
    <Group
      anchor="cli-skills"
      tocTitle={t("settings-v2.skills_cli_title")}
      title={
        <span className="flex items-center gap-2">
          {t("settings-v2.skills_cli_title")}
          {catalog && totalCount > 0 && (
            <span className="font-normal tabular-nums">{t("settings-skills.count", { count: totalCount })}</span>
          )}
        </span>
      }
      right={
        machineId && activeLauncher ? (
          <Button
            tone="quiet"
            icon="retry"
            size="sm"
            disabled={skillsLoading}
            onClick={() => setReloadTick((n) => n + 1)}
          >
            {t("settings-v2.skills_cli_refresh")}
          </Button>
        ) : undefined
      }
      footer={
        catalog && catalog.complete === false
          ? t("settings-v2.skills_cli_partial_footer")
          : t("settings-v2.skills_cli_footer")
      }
    >
      {launchers.length > 0 && (
        <div className="sv2-engine-bar">
          <Tabs
            label={t("settings-v2.skills_cli_tablist")}
            value={activeLauncher}
            onChange={setActiveLauncher}
            elementIds={SKILLS_IDS}
            items={launchers.map((opt) => ({
              id: opt.name,
              label: providerTitle(opt),
              testId: `skills-cli-tab-${opt.name}`,
              trailing: opt.name === defaultLauncher && launchers.length > 1
                ? <span className="sv2-skill-default-tag">{t("settings-v2.skills_cli_default_badge")}</span>
                : undefined,
            }))}
          />
          <p className="sv2-engine-hint">
            {machineName
              ? t("settings-v2.skills_cli_hint_on", { machine: machineName })
              : t("settings-v2.skills_cli_hint")}
          </p>
        </div>
      )}

      <div
        id={activeLauncher ? `skills-cli-panel-${activeLauncher}` : undefined}
        role="tabpanel"
        aria-labelledby={activeLauncher ? `skills-cli-tab-${activeLauncher}` : undefined}
        data-skills-cli-panel={activeLauncher || undefined}
      >
        {!infoLoaded ? (
          <div className="px-4 py-4">
            <Loading />
          </div>
        ) : infoError && !machineId ? (
          <RowFailed text={infoError} retry={t("settings-skills.retry")} onRetry={loadInfo} />
        ) : !machineId ? (
          <SettingsHint>{t("settings-v2.skills_cli_no_machine")}</SettingsHint>
        ) : machineOffline ? (
          <RowFailed
            text={t("settings-v2.skills_cli_offline", { machine: machineName })}
            retry={t("settings-skills.retry")}
            onRetry={() => setReloadTick((n) => n + 1)}
          />
        ) : skillsLoading ? (
          <div className="px-4 py-4">
            <Loading />
          </div>
        ) : skillsError ? (
          <RowFailed
            text={t("settings-v2.skills_cli_failed", { engine: activeLabel, error: skillsError })}
            retry={t("settings-skills.retry")}
            onRetry={() => setReloadTick((n) => n + 1)}
          />
        ) : groupedSkills.length === 0 ? (
          <SettingsHint>{t("settings-v2.skills_cli_empty", { engine: activeLabel })}</SettingsHint>
        ) : (
          groupedSkills.map((group) => (
            <div key={group.bucket} data-skills-source-group={group.bucket}>
              <div className="sv2-skill-source-head">
                <span>{group.label}</span>
                <span className="tabular-nums">{group.items.length}</span>
              </div>
              <div className="divide-y divide-line">
                {group.items.map(({ skill, location }) => {
                  const key = skill.id || `${skill.source}:${skill.name}`;
                  const expanded = expandedId === key;
                  const resolvedLocation =
                    skill.path ||
                    (location && location !== "." ? location : undefined) ||
                    (group.bucket === "workspace" && info?.cwd ? info.cwd : location);
                  return (
                    <div key={key} className="sv2-skill-item">
                      <button
                        type="button"
                        aria-expanded={expanded}
                        data-cli-skill={skill.name}
                        onClick={() => setExpandedId((cur) => (cur === key ? null : key))}
                        className="sv2-skill-row"
                      >
                        <div className="min-w-0 flex-1">
                          <div className="sv2-skill-name truncate">{skill.name}</div>
                          {skill.description && (
                            <div className="sv2-skill-desc truncate" title={skill.description}>
                              {skill.description}
                            </div>
                          )}
                        </div>
                        <div className="flex shrink-0 items-center gap-2">
                          <Pill tone={group.bucket === "builtin" ? undefined : "accent"}>{group.label}</Pill>
                          <Icon
                            name="chevron"
                            size={12}
                            stroke={2.2}
                            className="sv2-skill-chevron"
                            style={{ transform: expanded ? "rotate(180deg)" : "none" }}
                          />
                        </div>
                      </button>

                      {expanded && (
                        <div data-cli-skill-detail={skill.name} className="sv2-skill-detail">
                          {skill.description ? (
                            <p className="sv2-skill-detail-desc">{skill.description}</p>
                          ) : (
                            <p className="sv2-skill-detail-empty">{t("settings-v2.skills_cli_no_description")}</p>
                          )}
                          <dl className="sv2-skill-meta">
                            <dt>{t("settings-v2.skills_detail_source")}</dt>
                            <dd>{skill.source || group.label}</dd>
                            <dt>{t("settings-v2.skills_detail_engine")}</dt>
                            <dd>
                              {activeLabel}
                              {activeOption && activeLabel.toLowerCase() !== activeOption.name.toLowerCase() && (
                                <span className="ml-1.5 font-mono text-ink-3">({activeOption.name})</span>
                              )}
                            </dd>
                            {resolvedLocation && (
                              <>
                                <dt>{t("settings-v2.skills_detail_path")}</dt>
                                <dd className="font-mono break-all">{resolvedLocation}</dd>
                              </>
                            )}
                            <dt>{t("settings-v2.skills_detail_usage")}</dt>
                            <dd className="font-mono">@{skill.name}</dd>
                          </dl>
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            </div>
          ))
        )}
      </div>
    </Group>
  );
}
