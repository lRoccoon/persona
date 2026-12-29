// The model panel's data for a Persona chat (#5033, docs/web/web.md "Model pill and model panel"; docs/assistant/
// model-config.md "A conversation's own model"), and what a pick sends. The providers are what the assistant's computer
// lists for the main chat (`?purpose=assistant`): its rc-file aliases and PATH wrappers, plain claude and the Model
// providers that can run it (launchers and Messages-protocol direct APIs), each with its model list; then what can't run
// it there (Responses / Chat Completions direct APIs, providers out of the computer's scope or with their own sign-in…),
// listed off with the hub's reason rather than hidden. A chat that already runs keeps its engine (Claude Code can't
// resume a Codex thread, nor Codex a Claude transcript), so a provider of another engine is off there too, as in an
// Agent's panel; the new-conversation page runs nothing yet and offers every kind. Every pickable provider switches the
// same way, from the next message, so "Recommended" is the provider the chat runs on now and the others keep their own
// groups. Loaded with the panel, not with the composer.
import { t } from "../i18n";
import { modelQuotaReason } from "./quota";
import { agentId, agentName, providerAgent } from "./agent-kind";
import { assistantEngineId, isRuntimeLauncher } from "./assistant-execution";
import { explicitLauncherModel } from "./compatibility";
import { isExecutionProviderId } from "./execution-id";
import { canonicalLauncher, followedModel, type AssistantSetup } from "./assistant-models";
import { ALL_EFFORTS, defaultModel, effortOfModel, LAUNCHER_DEFAULT_MODEL_ID, modelName, typedModelOffered, type AgentModel, type LauncherDefault, type LauncherModels } from "./launcher-models";
import { isLauncherNotLoggedIn, isUnavailableNotLoggedIn } from "./launcher-health";
import { launcherSupervisionPolicy } from "./launcher-supervision";
import { validModelId } from "./model-id";
import { modelRowDescription } from "./model-copy";
import { cleanSetup, followDefaultRow, type PanelConfig, type PanelModel, type PanelProvider, type PanelState } from "./model-panel";
import { providerTitle } from "./provider-titles";
import { currentModelRow, defaultRunsName, modelLabel, type AssistantLaunchers, type ModelList } from "./session-models";
import { startSpeedOptions, type SpeedOption } from "./session-speed";
import type { ModelPick } from "./types";

/** A model of a launcher's list as the panel shows it: an ID typed before takes any of Claude Code's efforts (nobody
 *  knows which it has). */
function panelModel(m: AgentModel, engine: string, starting: boolean): PanelModel {
  const efforts = m.no_effort ? [] : m.effort_options !== undefined ? m.effort_options.map((o) => o.id) : m.efforts;
  const out: PanelModel = { id: m.id, name: modelName(m), efforts: efforts ?? (m.custom && engine === "claude" ? ALL_EFFORTS : []) };
  if (m.owned_by) out.owner = m.owned_by;
  const description = modelRowDescription(m);
  if (description) out.description = description;
  if (m.resolved) out.resolved = m.resolved;
  if (m.aliases?.length) out.aliases = m.aliases;
  if (m.default_effort) out.defaultEffort = m.default_effort;
  if (m.context_window) out.context = m.context_window;
  if (starting && engine === "codex") out.speeds = startSpeedOptions(m);
  if (m.custom) out.custom = true;
  if (m.edge_tier) out.edgeTier = m.edge_tier;
  return out;
}

export interface AssistantPanel {
  providers: PanelProvider[];
  state: PanelState;
}

export interface AssistantPanelOptions {
  /** The hub takes a model ID typed by hand for a Persona chat (`typed_models`). */
  typed?: boolean;
  /** The engine the chat runs, for a launcher the list doesn't have. */
  engine?: string;
  /** The chat already runs on `engine`: a provider of another engine can't take it over (the hub refuses it, 409
   *  `launcher_other_kind`), so it is listed off with why. Not set on the new-conversation page. */
  running?: boolean;
  /** A capable hub uses a separate, explicitly confirmed conversation switch. */
  switching?: boolean;
  supervision?: boolean;
  /** A new conversation may choose an advertised native speed for its first turn. */
  starting?: boolean;
  speeds?: readonly SpeedOption[];
  /** The default the chat follows when it is not `info.def` (Main chat's own, the background supervisor's:
   *  AssistantChat.def): a pick of a launcher with no model runs the model it names there (followedModel). */
  def?: LauncherDefault | null;
}

/** The panel's providers and state for a Persona chat running `setup`: `info` the computer's launchers for the main chat
 *  (undefined before they are read), `listOf` each launcher's list as read. */
export function assistantPanel(setup: AssistantSetup, info: AssistantLaunchers | undefined, listOf: (launcher: string) => ModelList, o: AssistantPanelOptions = {}): AssistantPanel {
  const { typed = false, engine = "claude", running = false } = o;
  const runs = assistantEngineId(engine);
  const launchers = info?.launchers ?? [];
  const def = o.def === undefined ? info?.def : o.def;
  // What a start on `launcher` with no model runs (a pick of its default entry sends none): the model the chat's default
  // names on it, as the hub fills it in, else what the launcher runs by default (`fixed`: its own model). Its summary
  // says it, and so does Claude Code's own default entry, as New Agent's Default row does (followDefaultRow).
  const followDefault = (list: LauncherModels | null | undefined, kind: string, launcher: string, fixed?: string) => {
    const followed = list?.locked ? undefined : followedModel(def, launcher);
    const defaultRuns = defaultRunsName(list, fixed, followed);
    const rows = (list?.models ?? []).map((m) => followDefaultRow(panelModel(m, kind, Boolean(o.starting)), defaultRuns, { own: m.default && !followed, setting: Boolean(followed) }));
    return { defaultRuns, rows };
  };
  const providers: PanelProvider[] = launchers.map((l) => {
    const kind = agentId(providerAgent(l.agent_type || l.agent || "claude", l.name));
    const normalizedKind = assistantEngineId(kind);
    const e = listOf(l.name);
    const isDefault = Boolean(def?.provider && canonicalLauncher(def.provider) === canonicalLauncher(l.name));
    const configuredModel = explicitLauncherModel(l.model);
    const configured = (isDefault && explicitLauncherModel(def?.model)) || configuredModel;
    const followed = e.list?.locked ? undefined : followedModel(def, l.name);
    const { defaultRuns, rows } = followDefault(e.list, kind, l.name, configuredModel);
    const p: PanelProvider = { id: l.name, name: providerTitle(l), engine: kind, models: null, isDefault, defaultModel: defaultRuns || undefined };
    if (e.error) p.error = e.error;
    if (e.errorCode) p.errorCode = e.errorCode;
    if (e.loading || (e.list === undefined && !e.error)) p.loading = true;
    if (e.list !== undefined) {
      let models = rows;
      // a launcher that fixes its own --model takes no model with a pick: what it runs by default, only
      if (e.list?.locked) models = models.filter((m) => m.id === defaultModel(e.list?.models ?? [])?.id);
      // no list to read (a direct API the computer can't ask, an older hub): the model it is configured with
      if (!models.length && configured && validModelId(configured)) models = [{ id: configured, name: modelLabel(configured), efforts: kind === "claude" ? ALL_EFFORTS : [] }];
      // a runtime launcher with no model list and no configured model still offers its own default so it can be chosen (#31512)
      if (!models.length && !configured && isRuntimeLauncher(l)) {
        models = [followDefaultRow({ id: LAUNCHER_DEFAULT_MODEL_ID, name: t("ui-modelpanel.default_row"), efforts: [] }, defaultRuns, { own: !followed, setting: Boolean(followed) })];
      }
      p.models = models.map((m) => {
        const unavailable = modelQuotaReason(e.list, m.resolved || m.id) ?? modelQuotaReason(e.list, m.id);
        return unavailable ? { ...m, unavailable } : m;
      });
    }
    // the provider it runs on stays as it is, whatever its kind: it is what the panel says the chat runs
    if (isLauncherNotLoggedIn(l)) {
      p.notLoggedIn = true;
      p.unavailable = t("lib-launcher-health.not_logged_in");
    } else if (running && !o.switching && normalizedKind !== runs && l.name !== setup.provider) p.unavailable = t("chat-modelpanel.other_engine", { from: agentName(runs), to: agentName(kind) });
    // A conversation that needs supervision (a direction leader, the supervisor) may only move to a launcher that
    // attests the policy; the one it runs on is kept whatever the policy now says (a leader started on an older pick, or
    // on an extension launcher), so its own models and effort stay pickable. Every other launcher without the policy
    // stays off with the reason — switching to one would be refused by the hub.
    else if (o.supervision && !launcherSupervisionPolicy(l) && l.name !== setup.provider) p.unavailable = t("chat-modelpanel.supervision_unavailable");
    else if (typed && typedModelOffered(kind, e.list)) p.typable = true;
    return p;
  });
  // what the chat runs on, when the list doesn't have it (yet): plain claude is always there; another one is gone.
  // Synthetic `execution:<channel>:<runtime>` routes are added from the execution catalog, never fetched as launchers.
  if (info && !isExecutionProviderId(setup.provider) && !providers.some((p) => p.id === setup.provider) && !info.unavailable.some((u) => u.name === setup.provider)) {
    const claude = setup.provider === "claude";
    const e = listOf(setup.provider);
    const models = e.list ? followDefault(e.list, engine, setup.provider).rows : setup.model ? [{ id: setup.model, name: modelLabel(setup.model), efforts: [] }] : [];
    providers.unshift({
      id: setup.provider, name: providerTitle({ name: setup.provider }), engine, models: claude && e.list === undefined && !e.error ? null : models,
      ...(claude ? { loading: e.loading || (e.list === undefined && !e.error), error: e.error, ...(e.errorCode ? { errorCode: e.errorCode } : {}) } : { unavailable: t("chat-modelpill.provider_gone") }),
    });
  }
  // what can't run it, a Paseo provider among them: that provider is its engine, never "paseo" (#8142); a direct API
  // provider carries no runtime agent and stays "api" rather than falling back to Claude Code.
  for (const u of info?.unavailable ?? []) {
    if (providers.some((p) => p.id === u.name)) continue;
    const direct = u.kind === "api";
    const notLoggedIn = isUnavailableNotLoggedIn(u);
    const eng = direct ? "api" : agentId(providerAgent(u.agent || "claude", u.name));
    let models: PanelModel[] | null = null;
    let loading: boolean | undefined;
    let error: string | undefined;
    let errorCode: string | undefined;
    if (notLoggedIn && u.name === setup.provider) {
      const e = listOf(u.name);
      const rows = e.list
        ? followDefault(e.list, eng, u.name).rows
        : setup.model
          ? [{ id: setup.model, name: modelLabel(setup.model), efforts: eng === "claude" ? ALL_EFFORTS : [] }]
          : [];
      models = e.list === undefined && !e.error && !setup.model ? null : rows;
      loading = e.loading;
      error = e.error;
      errorCode = e.errorCode;
    }
    providers.push({
      id: u.name,
      name: providerTitle(u),
      engine: eng,
      models,
      ...(loading ? { loading } : {}),
      ...(error ? { error } : {}),
      ...(errorCode ? { errorCode } : {}),
      unavailable: u.reason,
      ...(notLoggedIn ? { notLoggedIn: true } : {}),
      ...(u.resets_at ? { unavailableUntil: u.resets_at } : {}),
      ...(direct ? { direct: true } : {}),
    });
  }

  const own = providers.find((p) => p.id === setup.provider);
  const row = own?.models && !isExecutionProviderId(setup.provider) ? currentModelRow(listOf(setup.provider).list?.models ?? [], setup.model) : undefined;
  const launcherModel = explicitLauncherModel(launchers.find((l) => l.name === setup.provider)?.model);
  const fallbackDefault = own?.models?.find((m) => m.id === LAUNCHER_DEFAULT_MODEL_ID && m.providerDefault)?.id;
  const model = (setup.runtime || setup.channel ? setup.model : undefined) ?? row?.id ?? setup.model ?? (launcherModel && validModelId(launcherModel) ? launcherModel : undefined) ?? fallbackDefault;
  if (o.speeds?.length && model && own?.models) own.models = own.models.map((m) => (m.id === model ? { ...m, speeds: o.speeds } : m));
  const startSpeeds = o.starting ? own?.models?.find((m) => m.id === model)?.speeds : undefined;
  const speed = o.starting ? startSpeeds && (startSpeeds.some(({ id }) => id === setup.speed) ? setup.speed : "standard") : setup.speed;
  const state: PanelState = {
    // a running effort-suffixed id is its row at the level it carries, so the effort picker starts there and a new level
    // picks the row's id with that level (the hub sends the level's id)
    current: model ? cleanSetup({ provider: setup.provider, runtime: setup.runtime, channel: setup.channel, model, effort: effortOfModel(row, setup.model) ?? setup.effort, speed }) : null,
    recommended: own && !own.unavailable ? [setup.provider] : [],
  };
  return { providers, state };
}

/** What a pick of `config` keeps for the chat: the launcher, the model unless it explicitly follows the launcher's
 *  default ("default", or the sole default row of a locked launcher), and the effort when the setup has one.
 *  null: nothing to keep (an ID the hub would refuse, or the setup the chat already keeps as `current`). */
export function assistantPickOf(config: PanelConfig, list: LauncherModels | null | undefined, current: PanelConfig | null): ModelPick | null {
  if (!validModelId(config.model)) return null;
  const row = list?.models.find((m) => m.id === config.model);
  if (current && current.provider === config.provider && current.model === config.model && (current.effort || "") === (config.effort || "")) return null;
  const pick: ModelPick = { launcher: config.provider };
  const launcherDefault = config.model === "default" || Boolean(list?.locked && row?.default);
  if (!launcherDefault) pick.model = config.model;
  if (config.effort) pick.effort = config.effort;
  return pick;
}
