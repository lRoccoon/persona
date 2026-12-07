// Lazy Settings page for the Task Workspace module (#19908 P4-8).
// Hosts the workspace configuration for the active (or deep-linked) Manager:
//   1. Workspace preference & Workspace naming rules (/api/v1/modules/task-workspace/workspace-profiles)
//   2. Directions & direction notes (/api/v1/modules/task-workspace/directions*)
//   3. Task attention preferences (/api/v1/modules/task-workspace/attention-prefs + /assistant)
import { useEffect, useId, useMemo, useRef, useState, useSyncExternalStore } from "react";
import type { ModuleSettingsProps } from "../../core/module-host";
import { t } from "../../i18n";
import { api, ApiError, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import {
  resolveTodosV2AttentionPrefs,
  type ResolvedTodosV2AttentionPrefs,
} from "../../lib/labs-todos-v2";
import { MANAGER_HEADER, sameManager, shownManager } from "../../lib/manager-choice";
import { navigate } from "../../lib/router";
import { settingsHref } from "../../lib/settings-href";
import { patchAssistant, refreshAssistant, refreshTodos, useStore } from "../../lib/store";
import type { RepositoryLayout } from "../../lib/task-repositories";
import type { TodosV2AttentionPrefs as TodosV2AttentionPrefsPatch, TodosV2DigestWindowMinutes } from "../../lib/types";
import { useRepositoryRequestContext } from "../../lib/use-repository-request-context";
import {
  previewWorkspaceNaming,
  RULE_FIELDS,
  rulesPatch,
  sameRules,
  WORKSPACE_NAMING_VERSION,
  type WorkspaceNamingPreview as Preview,
  type WorkspaceRules,
} from "../../lib/workspace-naming";
import { Button, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { WorkspaceNamingPreview, WorkspaceRulesEditor } from "../../ui/WorkspaceNaming";
import { ConfigurationManager } from "../../views/settings/ConfigurationManager";
import { DirectionNotes } from "../../views/settings/DirectionNotes";
import { Group, Row, SettingsHint, settingsInputClass, Switch } from "../../views/settings/SettingsParts";
import { SettingsChapter } from "../../views/settings/SettingsToc";
import { TodosV2AttentionPrefs } from "../../views/settings/TodosV2AttentionPrefs";
import {
  fetchWorkspaceAttentionPrefs,
  fetchWorkspaceProfile,
  isAbortLikeError,
  isWorkspaceManagerOfflineError,
  isWorkspaceModuleUnavailableError,
  saveWorkspaceAttentionPrefs,
  updateWorkspaceProfile,
  workspaceDirectionNotesDeps,
  type WorkspaceProfile,
  type WorkspaceTaskPreference,
} from "./api";

interface AssistantConfigSnapshot extends TodosV2AttentionPrefsPatch {
  manager?: string;
  machine_id?: string;
  owner_words_triage_enabled?: boolean;
}

export function TaskWorkspaceSettings({ manager }: ModuleSettingsProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  return (
    <ConfigurationManager manager={manager}>
      {(target) => (
        <TaskWorkspaceSettingsForManager
          key={`${owner}:${target}`}
          manager={target}
          owner={owner}
          explicitManager={manager}
        />
      )}
    </ConfigurationManager>
  );
}

function TaskWorkspaceSettingsForManager({
  manager,
  owner,
  explicitManager,
}: {
  manager: string;
  owner: string;
  explicitManager?: string;
}) {
  const [profile, setProfile] = useState<WorkspaceProfile | null>(null);
  const [assistantMachineId, setAssistantMachineId] = useState("");
  const [ownerWordsTriage, setOwnerWordsTriage] = useState(false);
  const [attentionPrefs, setAttentionPrefs] = useState<ResolvedTodosV2AttentionPrefs | undefined>(undefined);
  const [loading, setLoading] = useState(true);
  const [stateError, setStateError] = useState<"unavailable" | "offline" | "error" | null>(null);
  const [errorMessage, setErrorMessage] = useState("");
  const [reloadTick, setReloadTick] = useState(0);
  const [prefBusy, setPrefBusy] = useState(false);
  const [ownerWordsTriageBusy, setOwnerWordsTriageBusy] = useState(false);
  const ownerWordsTriageBusyRef = useRef(false);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const directionDeps = useMemo(() => workspaceDirectionNotesDeps(manager, owner), [manager, owner]);

  useEffect(() => {
    const controller = new AbortController();
    let live = true;
    setLoading(true);
    setStateError(null);
    setErrorMessage("");

    void Promise.allSettled([
      fetchWorkspaceProfile({ manager, owner, signal: controller.signal }),
      fetchWorkspaceAttentionPrefs({ manager, owner, signal: controller.signal }),
      api<AssistantConfigSnapshot>("/assistant", {
        headers: { [MANAGER_HEADER]: manager },
        signal: controller.signal,
      }),
    ]).then(([profileRes, attnRes, assistantRes]) => {
      if (!live || controller.signal.aborted) return;

      if (profileRes.status === "rejected") {
        const err = profileRes.reason;
        if (isAbortLikeError(err)) return;
        if (isWorkspaceModuleUnavailableError(err)) {
          setStateError("unavailable");
        } else if (isWorkspaceManagerOfflineError(err)) {
          setStateError("offline");
        } else {
          setStateError("error");
          setErrorMessage(errorText(err));
        }
        setLoading(false);
        return;
      }

      setProfile(profileRes.value);

      const assistantInfo = assistantRes.status === "fulfilled" && assistantRes.value.manager === manager
        ? assistantRes.value
        : null;
      setAssistantMachineId(assistantInfo?.machine_id ?? "");
      setOwnerWordsTriage(assistantInfo?.owner_words_triage_enabled === true);

      const mergedRaw: TodosV2AttentionPrefsPatch = {
        ...(assistantInfo ?? {}),
        ...(attnRes.status === "fulfilled" && attnRes.value.manager === manager
          ? { todos_v2_digest_window_minutes: attnRes.value.digest_window_minutes }
          : {}),
      };
      setAttentionPrefs(resolveTodosV2AttentionPrefs(mergedRaw));
      setLoading(false);
    });

    return () => {
      live = false;
      controller.abort();
    };
  }, [manager, owner, reloadTick]);

  const openLabs = () => {
    navigate(`${settingsHref("labs", null, false)}#configuration-assistant-tasks-kernel-tasks_kernel`);
  };

  const setPreference = async (next: WorkspaceTaskPreference) => {
    if (!profile || profile.manager !== manager || prefBusy) return;
    setPrefBusy(true);
    try {
      const updated = await updateWorkspaceProfile({ task_workspace_preference: next }, { manager, owner });
      setProfile(updated);
      if (sameManager(manager, shownManager())) {
        void refreshAssistant().catch(() => {});
      }
      toast(t("task-workspace.settings_preference_saved"), "ok");
    } catch (err) {
      toast(t("task-workspace.settings_preference_failed", { error: errorText(err) }), "error");
    } finally {
      setPrefBusy(false);
    }
  };

  const setOwnerWordsTriageEnabled = async (next: boolean) => {
    if (!profile || profile.manager !== manager || ownerWordsTriageBusyRef.current) return;
    const prev = ownerWordsTriage;
    ownerWordsTriageBusyRef.current = true;
    setOwnerWordsTriageBusy(true);
    setOwnerWordsTriage(next);
    try {
      const updated = await api<AssistantConfigSnapshot>("/assistant", {
        method: "PATCH",
        headers: { [MANAGER_HEADER]: manager },
        body: JSON.stringify({ owner_words_triage_enabled: next }),
      });
      if (!mountedRef.current) return;
      const confirmed = typeof updated?.owner_words_triage_enabled === "boolean"
        ? updated.owner_words_triage_enabled
        : next;
      setOwnerWordsTriage(confirmed);
      if (sameManager(manager, shownManager())) {
        void refreshAssistant().catch(() => {});
      }
      toast(t("task-workspace.settings_owner_words_triage_saved"), "ok");
    } catch (err) {
      if (!mountedRef.current) return;
      setOwnerWordsTriage(prev);
      toast(t("task-workspace.settings_owner_words_triage_failed", { error: errorText(err) }), "error");
    } finally {
      ownerWordsTriageBusyRef.current = false;
      if (mountedRef.current) {
        setOwnerWordsTriageBusy(false);
      }
    }
  };

  const saveDigestWindow = async (minutes: TodosV2DigestWindowMinutes) => {
    const res = await saveWorkspaceAttentionPrefs(minutes, { manager, owner });
    const confirmed = res.digest_window_minutes;
    setAttentionPrefs((prev) =>
      prev ? { ...prev, todos_v2_digest_window_minutes: confirmed } : prev,
    );
    if (sameManager(manager, shownManager())) {
      patchAssistant({ todos_v2_digest_window_minutes: confirmed });
      void refreshTodos({ invalidate: true });
    }
  };

  const handlePrefsSaved = (patch: TodosV2AttentionPrefsPatch) => {
    setAttentionPrefs((prev) => (prev ? { ...prev, ...patch } : prev));
  };

  if (loading) {
    return (
      <div data-task-workspace-settings="" data-manager={manager} className="px-4 py-6">
        <Loading />
      </div>
    );
  }

  if (stateError === "unavailable") {
    return (
      <div data-task-workspace-settings="" data-manager={manager} data-state="unavailable">
        <Group title={t("task-workspace.settings_workspace_group")}>
          <div className="space-y-3 px-4 py-4">
            <p className="text-meta font-medium text-ink">{t("task-workspace.settings_unavailable_title")}</p>
            <p className="text-label leading-relaxed text-ink-2">{t("task-workspace.settings_unavailable_body")}</p>
            <div className="flex flex-wrap gap-2">
              <Button tone="secondary" size="sm" onClick={openLabs}>
                {t("task-workspace.settings_open_labs")}
              </Button>
            </div>
          </div>
        </Group>
      </div>
    );
  }

  if (stateError === "offline" || stateError === "error") {
    return (
      <div data-task-workspace-settings="" data-manager={manager} data-state={stateError}>
        <Group title={t("task-workspace.settings_workspace_group")}>
          <div className="space-y-3 px-4 py-4">
            <p className="text-meta font-medium text-ink">
              {t(stateError === "offline" ? "task-workspace.settings_offline_title" : "task-workspace.load_error_title")}
            </p>
            <p className="text-label leading-relaxed text-ink-2">
              {stateError === "offline" ? t("task-workspace.settings_offline_body") : errorMessage}
            </p>
            <Button tone="secondary" size="sm" icon="retry" onClick={() => setReloadTick((n) => n + 1)}>
              {t("task-workspace.retry")}
            </Button>
          </div>
        </Group>
      </div>
    );
  }

  return (
    <div data-task-workspace-settings="" data-manager={manager}>
      <Group anchor="task-workspace-intro">
        <SettingsHint>{t("task-workspace.settings_intro")}</SettingsHint>
      </Group>

      <SettingsChapter id="workspace-naming" title={t("task-workspace.settings_chapter_workspace")}>
        <Group
          anchor="workspace-naming"
          title={t("task-workspace.settings_workspace_group")}
          footer={t("task-workspace.settings_workspace_footer")}
        >
          <Row
            anchor="workspace-preference"
            label={t("settings-assistantsettings.workspace_preference")}
            hint={t("settings-assistantsettings.workspace_hint")}
            wrapHint
            stackOnNarrow
          >
            <select
              aria-label={t("settings-assistantsettings.workspace_preference")}
              value={profile?.task_workspace_preference ?? "prefer-existing"}
              disabled={!profile || profile.manager !== manager || prefBusy}
              className={`${settingsInputClass} w-full sm:w-auto pointer-coarse:min-h-11`}
              onChange={(e) => void setPreference(e.target.value as WorkspaceTaskPreference)}
            >
              <option value="prefer-existing">{t("settings-assistantsettings.workspace_prefer_existing")}</option>
              <option value="prefer-new">{t("settings-assistantsettings.workspace_prefer_new")}</option>
            </select>
          </Row>
          <Row
            anchor="owner-words-triage"
            label={t("task-workspace.settings_owner_words_triage_label")}
            hint={t("task-workspace.settings_owner_words_triage_hint")}
            wrapHint
          >
            <Switch
              on={ownerWordsTriage}
              onChange={(on) => void setOwnerWordsTriageEnabled(on)}
              disabled={!profile || profile.manager !== manager || ownerWordsTriageBusy}
              label={t("task-workspace.settings_owner_words_triage_label")}
            />
          </Row>
          {profile?.workspace_naming_version === WORKSPACE_NAMING_VERSION && (
            <WorkspaceProfileNamingSection
              manager={manager}
              owner={owner}
              profile={profile}
              defaultMachineId={assistantMachineId}
              onSaved={setProfile}
            />
          )}
        </Group>
      </SettingsChapter>

      <SettingsChapter id="directions" title={t("task-workspace.settings_chapter_directions")}>
        <DirectionNotes
          deps={directionDeps}
          onOpenPermissions={() => {
            navigate(`${settingsHref("persona", null, false, explicitManager)}#default-permissions`);
          }}
        />
      </SettingsChapter>

      <SettingsChapter id="attention-prefs" title={t("task-workspace.settings_chapter_attention")}>
        <Group
          anchor="attention-prefs"
          title={t("task-workspace.settings_attention_group")}
          footer={t("task-workspace.settings_attention_footer")}
        >
          <TodosV2AttentionPrefs
            manager={manager}
            alwaysShow
            standalone
            prefsOverride={attentionPrefs}
            onSaveDigestWindow={saveDigestWindow}
            onPrefsSaved={handlePrefsSaved}
          />
        </Group>
      </SettingsChapter>
    </div>
  );
}

function WorkspaceProfileNamingSection({
  manager,
  owner,
  profile,
  defaultMachineId,
  onSaved,
}: {
  manager: string;
  owner: string;
  profile: WorkspaceProfile;
  defaultMachineId: string;
  onSaved: (profile: WorkspaceProfile) => void;
}) {
  const context = useRepositoryRequestContext(manager, owner);
  const machines = useStore((s) => s.machines);
  const id = useId();
  const [open, setOpen] = useState(false);
  const [optionsOpen, setOptionsOpen] = useState(!defaultMachineId);
  const [draft, setDraft] = useState<WorkspaceRules>(() => profile.workspace_rules ?? {});
  const [saved, setSaved] = useState<WorkspaceRules>(() => profile.workspace_rules ?? {});
  const [machine, setMachine] = useState(defaultMachineId);
  const [layout, setLayout] = useState<RepositoryLayout>("container");
  const [busy, setBusy] = useState(false);
  const [previewBusy, setPreviewBusy] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<Preview>();
  const sequence = useRef(0);
  const saving = useRef(false);

  const inherited = profile.system_defaults ?? {};
  const dirty = !sameRules(draft, saved);
  const hasOverrides = RULE_FIELDS.some((field) => draft[field] !== undefined);

  const invalidate = () => {
    sequence.current++;
    setResult(undefined);
    setPreviewBusy(false);
    setError("");
  };

  const failure = (err: unknown, fallback: string) => {
    if (err instanceof ApiError && err.code?.startsWith("workspace_naming_")) {
      setResult({
        status: "invalid",
        sample: true,
        diagnostics: [{
          code: err.code.slice("workspace_naming_".length),
          field: typeof err.body.field === "string" ? err.body.field : "workspace_rules",
          severity: "error",
        }],
      });
      setError(err.status === 400 ? t("workspace-naming.check_fields") : fallback);
      return;
    }
    setError(fallback);
  };

  const save = async () => {
    if (!context.isCurrent() || saving.current) return;
    saving.current = true;
    setBusy(true);
    setError("");
    try {
      const updated = await updateWorkspaceProfile({ workspace_rules: rulesPatch(draft) }, { manager, owner });
      if (!context.isCurrent()) return;
      const nextRules = updated.workspace_rules ?? {};
      if (!sameRules(nextRules, draft) || updated.manager !== manager) {
        throw new Error("Unconfirmed workspace rules");
      }
      setSaved({ ...draft });
      onSaved(updated);
    } catch (err) {
      if (context.isCurrent()) failure(err, t("workspace-naming.save_failed"));
    } finally {
      if (context.isCurrent()) {
        saving.current = false;
        setBusy(false);
      }
    }
  };

  const reload = async () => {
    if (!context.isCurrent() || saving.current) return;
    saving.current = true;
    setBusy(true);
    setError("");
    try {
      const fresh = await fetchWorkspaceProfile({ manager, owner });
      if (!context.isCurrent()) return;
      const nextRules = fresh.workspace_rules ?? {};
      invalidate();
      setSaved(nextRules);
      onSaved(fresh);
    } catch {
      if (context.isCurrent()) setError(t("workspace-naming.failed"));
    } finally {
      if (context.isCurrent()) {
        saving.current = false;
        setBusy(false);
      }
    }
  };

  const preview = async () => {
    const generation = ++sequence.current;
    setPreviewBusy(true);
    setError("");
    setResult(undefined);
    try {
      const response = await previewWorkspaceNaming(context, undefined, {
        machine_id: machine,
        layout,
        selected_repo_ids: [],
        workspace_rules: rulesPatch(draft),
      });
      if (context.isCurrent() && generation === sequence.current) setResult(response);
    } catch (err) {
      if (context.isCurrent() && generation === sequence.current) failure(err, t("workspace-naming.preview_failed"));
    } finally {
      if (context.isCurrent() && generation === sequence.current) setPreviewBusy(false);
    }
  };

  return (
    <div data-workspace-naming="" className="min-w-0">
      <Button
        tone="quiet"
        expanded={open}
        aria-controls={open ? id : undefined}
        className="workspace-naming-toggle"
        onClick={() => setOpen((v) => !v)}
      >
        <span className="flex-1 text-left">{t("workspace-naming.title")}</span>
        <Icon name={open ? "chevronDown" : "chevronRight"} size={14} className="text-ink-3" />
      </Button>
      {open && (
        <div id={id} className="min-w-0 space-y-4 border-t border-line px-4 py-3">
          <p className="text-label text-ink-2">{t("workspace-naming.scope")}</p>
          <WorkspaceRulesEditor
            value={draft}
            inherited={inherited}
            defaultSource="system"
            disabled={busy}
            diagnostics={result?.diagnostics}
            branchSources={result?.branch_sources}
            onChange={(value) => {
              invalidate();
              setDraft(value);
            }}
          />
          <div className="min-w-0 space-y-2 border-t border-line pt-3">
            <div className="flex flex-wrap items-center gap-2">
              <Button tone="secondary" busy={previewBusy} disabled={!machine || busy} onClick={() => void preview()}>
                {t("workspace-naming.preview")}
              </Button>
              <Button
                tone="quiet"
                expanded={optionsOpen}
                aria-controls={`${id}-options`}
                onClick={() => setOptionsOpen((v) => !v)}
              >
                {t("workspace-naming.preview_options")}
                <Icon name={optionsOpen ? "chevronDown" : "chevronRight"} size={12} />
              </Button>
            </div>
            <div hidden={!optionsOpen} id={`${id}-options`} className="min-w-0 space-y-2">
              <div className="workspace-naming-options flex min-w-0 flex-col gap-2 sm:flex-row">
                <label className="block min-w-0 text-label text-ink-2 sm:flex-1">
                  {t("workspace-naming.computer")}
                  <select
                    aria-label={t("workspace-naming.computer")}
                    className={`${settingsInputClass} mt-1 min-w-0 pointer-coarse:min-h-11`}
                    value={machine}
                    onChange={(e) => {
                      invalidate();
                      setMachine(e.target.value);
                    }}
                  >
                    <option value="">{t("workspace-naming.choose_computer")}</option>
                    {machines.map((m) => (
                      <option key={m.id} value={m.id}>
                        {m.name || m.id}
                      </option>
                    ))}
                  </select>
                </label>
                <label className="block min-w-0 text-label text-ink-2 sm:flex-1">
                  {t("workspace-naming.layout")}
                  <select
                    aria-label={t("workspace-naming.layout")}
                    className={`${settingsInputClass} mt-1 min-w-0 pointer-coarse:min-h-11`}
                    value={layout}
                    onChange={(e) => {
                      invalidate();
                      setLayout(e.target.value as RepositoryLayout);
                    }}
                  >
                    <option value="container">{t("workspace-naming.container")}</option>
                    <option value="root">{t("workspace-naming.root")}</option>
                  </select>
                </label>
              </div>
            </div>
            <WorkspaceNamingPreview result={result} loading={previewBusy} />
          </div>
          {(dirty || hasOverrides) && (
            <footer className="workspace-naming-actions">
              {hasOverrides && (
                <Button tone="quiet" disabled={busy} onClick={() => { invalidate(); setDraft({}); }}>
                  {t("workspace-naming.reset")}
                </Button>
              )}
              {dirty && (
                <>
                  <span className="text-meta text-ink-3">{t("workspace-naming.unsaved")}</span>
                  <Button tone="primary" busy={busy} onClick={() => void save()}>
                    {t("common.save")}
                  </Button>
                </>
              )}
            </footer>
          )}
          {error && (
            <>
              <p role="alert" className="text-label text-red">{error}</p>
              <Button tone="quiet" disabled={busy} onClick={() => void reload()}>
                {t("workspace-naming.reload")}
              </Button>
            </>
          )}
        </div>
      )}
    </div>
  );
}
