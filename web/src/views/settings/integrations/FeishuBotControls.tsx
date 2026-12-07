import { Fragment, useState } from "react";
import { t } from "../../../i18n";
import type { BotFeatures, BotTopicChat, FeishuBotStatus, TopicTodoMode } from "../../../lib/feishu-bot";
import { Button } from "../../../ui/atoms";
import type { IconName } from "../../../ui/icons";
import { Group, Row, settingsInputClass, Switch } from "../SettingsParts";

export const FEATURES: { key: keyof BotFeatures; icon: IconName; title: string; detail: string }[] = [
  { key: "main", icon: "spark", title: t("settings-feishubot.feature_main_title"), detail: t("settings-feishubot.feature_main_detail") },
  { key: "cards", icon: "hand", title: t("settings-feishubot.feature_cards_title"), detail: t("settings-feishubot.feature_cards_detail") },
  { key: "all_cards", icon: "bell", title: t("settings-feishubot.feature_all_cards_title"), detail: t("settings-feishubot.feature_all_cards_detail") },
  { key: "pushes", icon: "send", title: t("settings-feishubot.feature_pushes_title"), detail: t("settings-feishubot.feature_pushes_detail") },
  { key: "agent_done", icon: "check", title: t("settings-feishubot.feature_agent_done_title"), detail: t("settings-feishubot.feature_agent_done_detail") },
  { key: "answer_new_card", icon: "bell", title: t("settings-feishubot.feature_answer_new_card_title"), detail: t("settings-feishubot.feature_answer_new_card_detail") },
  { key: "read_group", icon: "search", title: t("settings-feishubot.feature_read_group_title"), detail: t("settings-feishubot.feature_read_group_detail") },
  { key: "read_group_direct", icon: "chat", title: t("settings-feishubot.feature_read_group_direct_title"), detail: t("settings-feishubot.feature_read_group_direct_detail") },
  { key: "topic_cot", icon: "spark", title: t("settings-feishubot.feature_topic_cot_title"), detail: t("settings-feishubot.feature_topic_cot_detail") },
  { key: "dm_cot", icon: "spark", title: t("settings-feishubot.feature_dm_cot_title"), detail: t("settings-feishubot.feature_dm_cot_detail") },
  { key: "cot_answer", icon: "spark", title: t("settings-feishubot.feature_cot_answer_title"), detail: t("settings-feishubot.feature_cot_answer_detail") },
  { key: "sync", icon: "loop", title: t("settings-feishubot.feature_sync_title"), detail: t("settings-feishubot.feature_sync_detail") },
  { key: "reports", icon: "list", title: t("settings-feishubot.feature_reports_title"), detail: t("settings-feishubot.feature_reports_detail") },
  { key: "board", icon: "pin", title: t("settings-feishubot.feature_board_title"), detail: t("settings-feishubot.feature_board_detail") },
  { key: "workbench", icon: "home", title: t("settings-feishubot.feature_workbench_title"), detail: t("settings-feishubot.feature_workbench_detail") },
  { key: "only_conclusions", icon: "check", title: t("settings-feishubot.feature_only_conclusions_title"), detail: t("settings-feishubot.feature_only_conclusions_detail") },
  { key: "report_steps", icon: "list", title: t("settings-feishubot.feature_report_steps_title"), detail: t("settings-feishubot.feature_report_steps_detail") },
  { key: "meetings", icon: "video", title: t("settings-feishubot.feature_meetings_title"), detail: t("settings-feishubot.feature_meetings_detail") },
  { key: "agents", icon: "agent", title: t("settings-feishubot.feature_agents_title"), detail: t("settings-feishubot.feature_agents_detail") },
];

export const STEPS = [
  t("settings-feishubot.step_create_app"),
  t("settings-feishubot.step_permissions"),
  t("settings-feishubot.step_sync_permissions"),
  t("settings-feishubot.step_events"),
  t("settings-feishubot.step_publish"),
];

export function TopicGroups({ status, saving, save, title, prependRows }: {
  status: FeishuBotStatus;
  saving: boolean;
  save: (groups: BotTopicChat[]) => Promise<boolean>;
  title: string;
  prependRows?: React.ReactNode;
}) {
  const groups = status.topic_chats ?? [];
  const [adding, setAdding] = useState(false);
  const [chatID, setChatID] = useState("");
  const [name, setName] = useState("");
  const [strict, setStrict] = useState(false);
  const add = async () => {
    if (await save([...groups, { chat_id: chatID.trim(), name: name.trim(), require_owner_mention: strict }])) {
      setAdding(false);
      setChatID("");
      setName("");
      setStrict(false);
    }
  };
  return (
    <Group title={title} footer={t("settings-feishubot.topic_policy_footer")} anchor="topic-groups">
      {prependRows}
      <Row label={t("settings-feishubot.topic_home")} hint={t("settings-feishubot.topic_home_hint")} wrapHint stackOnNarrow>
        <select aria-label={t("settings-feishubot.topic_home")} className={settingsInputClass} disabled={saving || !groups.length} value={groups.find((g) => g.home)?.chat_id ?? ""}
          onChange={(e) => void save(groups.map((g) => ({ ...g, home: g.chat_id === e.target.value })))}>
          <option value="">{t(groups.some((g) => g.home) ? "settings-feishubot.topic_home_default" : "settings-feishubot.topic_home_none")}</option>
          {groups.map((g) => <option key={g.chat_id} value={g.chat_id}>{g.name || g.chat_id}</option>)}
        </select>
      </Row>
      {groups.map((g) => {
        const group = g.name || g.chat_id;
        return (
          <Fragment key={g.chat_id}>
            <Row label={group} hint={t("settings-feishubot.topic_owner_mention")} wrapHint>
              <Switch on={g.require_owner_mention ?? false} disabled={saving} label={t("settings-feishubot.topic_mention_for", { name: group })}
                onChange={(required) => void save(groups.map((item) => item.chat_id === g.chat_id ? { ...item, require_owner_mention: required } : item))} />
            </Row>
            {g.todo_mode !== undefined && (
              <Row label={t("settings-feishubot.topic_todo_for", { name: group })} wrapHint stackOnNarrow>
                <select aria-label={t("settings-feishubot.topic_todo_for", { name: group })} className={`${settingsInputClass} min-h-11`} disabled={saving} value={g.todo_mode}
                  onChange={(e) => {
                    const mode = e.target.value as TopicTodoMode;
                    void save(groups.map((item) => ({
                      ...item,
                      home: undefined,
                      todo_mode: item.chat_id === g.chat_id ? mode : undefined,
                    })));
                  }}>
                  <option value="answer_only">{t("settings-feishubot.topic_todo_answer_only")}</option>
                  <option value="main_decides">{t("settings-feishubot.topic_todo_main_decides")}</option>
                  <option value="always_todo">{t("settings-feishubot.topic_todo_always")}</option>
                </select>
              </Row>
            )}
          </Fragment>
        );
      })}
      {adding ? (
        <div className="space-y-3 px-4 py-3">
          <label className="block text-label text-ink">{t("settings-feishubot.topic_group_id")}<input className={settingsInputClass} value={chatID} disabled={saving} onChange={(e) => setChatID(e.target.value)} /></label>
          <label className="block text-label text-ink">{t("settings-feishubot.topic_group_name")}<input className={settingsInputClass} value={name} disabled={saving} onChange={(e) => setName(e.target.value)} /></label>
          <Row label={t("settings-feishubot.topic_owner_mention")} wrapHint>
            <Switch on={strict} disabled={saving} label={t("settings-feishubot.topic_owner_mention")} onChange={setStrict} />
          </Row>
          <div className="flex flex-wrap justify-end gap-2">
            <Button disabled={saving} onClick={() => setAdding(false)}>{t("common.cancel")}</Button>
            <Button tone="accent" busy={saving} disabled={saving || !chatID.trim() || groups.some((g) => g.chat_id === chatID.trim())} onClick={() => void add()}>{t("settings-feishubot.topic_add")}</Button>
          </div>
        </div>
      ) : <div className="flex justify-end px-4 py-2.5"><Button disabled={saving || groups.length >= 50} onClick={() => setAdding(true)}>{t("settings-feishubot.topic_add")}</Button></div>}
    </Group>
  );
}
