import { t } from "../i18n";
import { api, ApiError } from "./api";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";
import { MANAGER_HEADER, sameManager, shownManager } from "./manager-choice";
import { patchAssistant } from "./store";
import type { AssistantInfo } from "./types";

const field = "settings_v2";
type Profile = Pick<AssistantInfo, "manager" | "settings_v2" | "settings_revision">;

function configuration(enabled: boolean): ConfigurationDocument {
  return {
    schema_version: CONFIGURATION_VERSION,
    id: "assistant-settings-v2",
    revision: String(enabled),
    title: t("settings-nav.tab_labs"),
    groups: [{
      id: "settings-v2",
      title: t("settings-labs.trial"),
      fields: [{
        id: field,
        kind: "toggle",
        default: true,
        title: t("settings-labs.settings_v2_title"),
        description: t("settings-labs.settings_v2_hint"),
        details: [
          { title: t("settings-labs.scope"), description: t("settings-labs.settings_v2_scope") },
          { title: t("settings-labs.activation"), description: t("settings-labs.settings_v2_activation") },
          { title: t("settings-labs.rollback"), description: t("settings-labs.settings_v2_rollback") },
        ],
      }],
    }],
    values: { [field]: enabled },
  };
}

export function settingsV2LabsSource(manager: string): ConfigurationSource {
  const headers = { [MANAGER_HEADER]: manager };
  return {
    key: `labs:assistant-settings-v2:${manager}`,
    async read(signal) {
      const profile = await api<Profile>("/assistant", { headers, signal });
      if (profile.manager !== manager || typeof profile.settings_v2 !== "boolean") {
        throw new ConfigurationError("configuration_unavailable");
      }
      return configuration(profile.settings_v2);
    },
    async update(update, signal) {
      const refused = checkUpdate(configuration(update.revision === "true"), update);
      if (refused) throw refused;
      const enabled = update.reset?.includes(field) ? true : update.changes?.[field] === true;
      try {
        const profile = await api<Profile>("/assistant", { method: "PUT", headers, signal, json: { [field]: enabled } });
        if (profile.manager !== manager || profile.settings_v2 !== enabled) {
          throw new ConfigurationError("configuration_unavailable");
        }
        if (sameManager(manager, shownManager())) {
          patchAssistant({ settings_v2: profile.settings_v2, settings_revision: profile.settings_revision });
        }
        return configuration(enabled);
      } catch (e) {
        if (e instanceof ApiError) throw ConfigurationError.fromBody(e.body, e.status);
        throw e;
      }
    },
  };
}
