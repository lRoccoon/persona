// Settings v2 polished General page (#23352):
// Consolidates General into 5 high-cohesion titled cards with 1:1 SSOT right-rail TOC alignment,
// unified 13.5px dark headings, inline single-line compact hints, and zero outer footers or cross-domain clutter:
// 1. Language (UI + assistant/hub reply language)
// 2. Translation (the assistant-wide switch, auto-translate, model, reply display, target language, mail & Lark chats in one card)
// 3. Start & Main Chat (start page, reply animation, starred messages, Needs you auto-open, return position)
// 4. Templates (named configuration sets applied in one step with preview, shareable by link)
// 5. About Persona (desktop app local options when available, source code, Developing Persona diagnostics)
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { getToken, isAbort } from "../../lib/api";
import { plainErrorText } from "./plain-error-text";
import { hasSlots } from "../../lib/extension-slots";
import { setMainChatReturnPosition, useMainChatReturnPosition } from "../../lib/main-chat-return-choice";
import { otherManager, shownManager, useChosenManager } from "../../lib/manager-choice";
import { managerOf, useRoster } from "../../lib/managers";
import { modelPurpose, modelSummary, switchModelPurpose, type ModelPurposeBody } from "../../lib/model-config";
import { setNeedsYouAutoOpen, useNeedsYouAutoOpen } from "../../lib/needs-you-auto-open-choice";
import { defaultReplyMode, setDefaultReplyMode, type ReplyTranslationMode } from "../../lib/reply-translation-mode";
import { ordered, useSidebarPrefs } from "../../lib/sidebar-pages";
import { showTurnedOnPage } from "../../lib/sidebar-page-more";
import { setStarredEnabled, useStarredSetting } from "../../lib/starred-summary";
import { startPageGone, useExtensionPagesKnown } from "../../lib/start-page";
import { resolveStartPageKey, useStartPage, useStartPageSynced } from "../../lib/start-page-choice";
import { useLarkOn, useStore } from "../../lib/store";
import {
  LANGUAGES,
  larkChatChoices,
  setTranslatePrefs,
  useTranslatePrefs,
  type TranslateChat,
} from "../../lib/translate";
import { noteTranslationOff } from "../../lib/translation-switch";
import { useWorkspaceBoardSetting } from "../../lib/workspace-board-setting";
import { Button, Dialog, IconButton, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { setReplyMotionEnabled, useReplyMotionSetting } from "../../ui/stream/reply-motion";
import { LarkAvatar } from "../inbox/InboxParts";
import { useNavPages } from "../SidebarParts";
import { AccountLanguageRow } from "../settings/AccountLanguageRow";
import { DevModeRows } from "../settings/DevModeSettings";
import { PlacementUsageRows } from "./PlacementUsageRows";
import { ReplyMotionPreview, TranslationDisplayPreview } from "../settings/GeneralSettingPreviews";
import { LanguageRow } from "../settings/LanguageRow";
import {
  CompactRowHints,
  Group,
  Row,
  SettingMetaBadge,
  Switch,
} from "../settings/SettingsParts";
import { SettingsSelect } from "../settings/SettingsSelect";
import { chooseStartPage } from "../settings/StartPage";
import { TemplatesGroup } from "../settings/Templates";

export function GeneralPage({ onModel }: { onModel: () => void }) {
  return (
    <>
      <Group title={t("settings-v2.section_language")} anchor="general-basics">
        <LanguageRow />
        <AccountLanguageRow />
      </Group>

      <TranslationCard onModel={onModel} />

      <StartAndChatCard />

      <TemplatesGroup collapsible />

      <AboutPersonaCard />
    </>
  );
}

function TranslationCard({ onModel }: { onModel: () => void }) {
  const prefs = useTranslatePrefs();
  const [model, setModel] = useState<ModelPurposeBody | null>(null);
  const [picking, setPicking] = useState(false);
  const [replyMode, setReplyMode] = useState(defaultReplyMode);
  const lark = useLarkOn();
  const roster = useRoster();
  const other = otherManager(useChosenManager() ?? undefined);
  const defaultName = other ? managerOf(roster, roster?.default ?? "")?.name ?? "" : "";
  const [switching, setSwitching] = useState(false);
  const purpose = model?.purpose;
  const off = purpose?.disabled === true;

  const allowTranslation = async (on: boolean) => {
    if (!purpose || switching) return;
    setSwitching(true);
    setModel((m) => m && { ...m, purpose: { ...m.purpose, disabled: !on } });
    try {
      const saved = await switchModelPurpose(purpose, !on);
      setModel(saved);
      noteTranslationOff(roster?.default ?? shownManager(), saved.purpose.disabled === true);
    } catch (e) {
      // Changed on another device meanwhile (409), or not saved: show what the server has.
      setModel(await modelPurpose("translate").catch(() => ({ ...model!, purpose })));
      toast(t("settings-assistantsettings.save_failed", { error: plainErrorText(e) }), "error");
    } finally {
      setSwitching(false);
    }
  };

  useEffect(() => {
    let live = true;
    modelPurpose("translate").then(
      (body) => {
        if (live) setModel(body);
      },
      () => {},
    );
    return () => {
      live = false;
    };
  }, []);

  const modelHint = other
    ? t("settings-translationsettings.model_default_note", { name: defaultName })
    : model?.purpose
      ? modelSummary(model.purpose, model.providers)
      : t("settings-v2.translate_model_hint");

  return (
    <>
      <Group title={t("settings-nav.tab_translate")} anchor="settings-translation" collapsible>
        {purpose?.can_disable && (
          <Row
            icon="translate"
            anchor="translate-allow"
            label={t("settings-translationsettings.allow")}
            hint={t("settings-translationsettings.allow_hint")}
            wrapHint
          >
            <Switch
              on={!off}
              disabled={switching}
              onChange={(on) => void allowTranslation(on)}
              label={t("settings-translationsettings.allow")}
            />
          </Row>
        )}
        <Row
          icon={purpose?.can_disable ? undefined : "translate"}
          anchor="translate-auto"
          label={t("settings-translationsettings.auto")}
          hint={off ? t("settings-translationsettings.off_reason") : t("settings-v2.translate_auto_hint")}
          wrapHint
        >
          <Switch
            on={prefs.enabled && !off}
            disabled={off}
            onChange={(on) => setTranslatePrefs({ enabled: on })}
            label={t("settings-translationsettings.auto")}
          />
        </Row>

        <Row
          anchor="translate-model"
          label={t("settings-translationsettings.model")}
          hint={modelHint}
          wrapHint
          onClick={other ? undefined : onModel}
        />

        <CompactRowHints.Provider value={false}>
          <div>
            <Row
              anchor="translate-reply-display"
              label={t("settings-translationsettings.reply_display")}
              hint={off ? t("settings-translationsettings.off_reason") : t("settings-general.reply_display_hint")}
              wrapHint
              stackOnNarrow
            >
              <SettingsSelect
                value={replyMode}
                disabled={off}
                options={[
                  { value: "bilingual", label: t("chat-messageactions.translation_bilingual") },
                  { value: "translation", label: t("chat-messageactions.translation_only") },
                ]}
                onChange={(mode) => {
                  setDefaultReplyMode(mode as ReplyTranslationMode);
                  setReplyMode(mode as ReplyTranslationMode);
                }}
                ariaLabel={t("settings-translationsettings.reply_display")}
              />
            </Row>
            <TranslationDisplayPreview mode={replyMode} />
          </div>
        </CompactRowHints.Provider>

        {prefs.enabled && !off && (
          <>
            <Row
              anchor="translate-target"
              label={t("settings-translationsettings.target")}
              hint={t("settings-v2.translate_target_hint")}
              wrapHint
              stackOnNarrow
            >
              <SettingsSelect
                value={prefs.target}
                options={LANGUAGES.map((l) => ({ value: l.code, label: l.name }))}
                onChange={(target) => setTranslatePrefs({ target })}
                ariaLabel={t("settings-translationsettings.target")}
              />
            </Row>

            <Row
              icon="mail"
              anchor="translate-mail"
              label={t("settings-translationsettings.mail")}
              hint={t("settings-translationsettings.mail_switch")}
              wrapHint
            >
              <Switch
                on={prefs.mail}
                onChange={(on) => setTranslatePrefs({ mail: on })}
                label={t("settings-translationsettings.mail_switch")}
              />
            </Row>

            {lark && (
              <Row
                icon="chat"
                anchor="translate-lark-chats"
                label={t("settings-translationsettings.lark_chats")}
                hint={t("settings-translationsettings.scope_footer")}
                wrapHint
                onClick={() => setPicking(true)}
              >
                <span className="text-ink-3">
                  {prefs.chats.length
                    ? t("settings-translationsettings.chat_count", { count: prefs.chats.length })
                    : t("settings-translationsettings.none")}
                </span>
              </Row>
            )}

            {lark &&
              prefs.chats.map((c) => (
                <Row key={c.id} label={c.name} hint={t("settings-translationsettings.picked_title")}>
                  <IconButton
                    icon="x"
                    label={t("settings-translationsettings.stop", { name: c.name })}
                    size={24}
                    iconSize={12}
                    onClick={() =>
                      setTranslatePrefs({ chats: prefs.chats.filter((x) => x.id !== c.id) })
                    }
                  />
                </Row>
              ))}
          </>
        )}
      </Group>

      {lark && picking && (
        <TranslationChatPicker
          selected={prefs.chats}
          onClose={() => setPicking(false)}
          onSave={(chats) => setTranslatePrefs({ chats })}
        />
      )}
    </>
  );
}

function TranslationChatPicker({
  selected,
  onClose,
  onSave,
}: {
  selected: TranslateChat[];
  onClose: () => void;
  onSave: (chats: TranslateChat[]) => void;
}) {
  const [picked, setPicked] = useState(selected);
  const [choices, setChoices] = useState<Awaited<ReturnType<typeof larkChatChoices>> | null>(null);
  const [error, setError] = useState("");
  const [failed, setFailed] = useState(false);
  const [loading, setLoading] = useState(true);
  const [query, setQuery] = useState("");
  const abortRef = useRef<AbortController | null>(null);

  const loadChoices = useCallback(() => {
    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;
    // Retries keep the loading feedback visible while the new list is in flight.
    setLoading(true);
    setFailed(false);
    setError("");
    larkChatChoices(getToken(), controller.signal)
      .then((list) => {
        if (!controller.signal.aborted) {
          setChoices(list);
          setLoading(false);
        }
      })
      .catch((e) => {
        if (isAbort(e) || controller.signal.aborted) return;
        setError(plainErrorText(e));
        setFailed(true);
        setChoices([]);
        setLoading(false);
      });
  }, []);

  useEffect(() => {
    loadChoices();
    return () => abortRef.current?.abort();
  }, [loadChoices]);

  const rows = useMemo(() => {
    const out: TranslateChat[] = [...selected];
    for (const c of choices ?? []) {
      if (!out.some((x) => x.id === c.id)) out.push({ id: c.id, name: c.name });
    }
    const q = query.trim().toLocaleLowerCase();
    return q ? out.filter((c) => c.name.toLocaleLowerCase().includes(q)) : out;
  }, [selected, choices, query]);

  const toggle = (c: TranslateChat) =>
    setPicked((p) => (p.some((x) => x.id === c.id) ? p.filter((x) => x.id !== c.id) : [...p, c]));

  return (
    <Dialog
      open
      onClose={onClose}
      title={t("settings-translationsettings.picker_title")}
      width={460}
      footer={
        <>
          <Button tone="quiet" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button
            tone="accent"
            onClick={() => {
              onSave(picked);
              onClose();
            }}
          >
            {t("settings-translationsettings.done")}
          </Button>
        </>
      }
    >
      <label className="sv2-picker-search">
        <Icon name="search" size={13} stroke={2} className="shrink-0 text-ink-3" />
        <input
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          placeholder={t("settings-translationsettings.search")}
          aria-label={t("settings-translationsettings.search")}
          className="min-w-0 flex-1 bg-transparent text-meta text-ink outline-none placeholder:text-ink-3"
        />
      </label>
      {failed && (
        <div
          className="mt-2 flex flex-wrap items-center justify-between gap-2 rounded-control bg-inset px-3 py-2"
          data-lark-chat-load-error=""
        >
          <p role="alert" className="min-w-0 flex-1 text-label text-red">{error}</p>
          <Button size="sm" tone="secondary" icon="retry" testId="lark-chat-retry" onClick={loadChoices}>
            {t("settings.retry")}
          </Button>
        </div>
      )}
      <div className="mt-2 max-h-[46vh] overflow-y-auto">
        {loading && rows.length === 0 ? (
          <div className="py-4">
            <Loading label={t("settings-translationsettings.loading")} />
          </div>
        ) : !rows.length ? (
          failed ? null : (
            <p className="py-6 text-center text-meta text-ink-3">
              {query
                ? t("settings-translationsettings.no_match")
                : t("settings-translationsettings.no_chats")}
            </p>
          )
        ) : (
          rows.map((c) => {
            const on = picked.some((x) => x.id === c.id);
            const conv = choices?.find((x) => x.id === c.id);
            return (
              <button
                key={c.id}
                type="button"
                role="checkbox"
                aria-checked={on}
                onClick={() => toggle(c)}
                className="flex w-full items-center gap-3 rounded-control px-2 py-1.5 text-left transition-colors hover:bg-hover"
              >
                <LarkAvatar
                  name={c.name}
                  size={28}
                  avatarURL={conv?.avatar_url}
                  avatar={conv?.avatar}
                />
                <span className="min-w-0 flex-1 truncate text-meta text-ink">{c.name}</span>
                <span className="sv2-check-dot" data-checked={on ? "true" : "false"}>
                  {on && <Icon name="check" size={11} stroke={3} />}
                </span>
              </button>
            );
          })
        )}
        {loading && rows.length > 0 && (
          <div className="py-2">
            <Loading label={t("settings-translationsettings.loading")} />
          </div>
        )}
      </div>
    </Dialog>
  );
}

function StartAndChatCard() {
  const { all, starredKnown } = useNavPages();
  const order = useSidebarPrefs().order;
  const startKey = useStartPage();
  const synced = useStartPageSynced() !== false;
  const slots = useStore((s) => hasSlots(s.features));
  const online = useStore((s) => s.conn === "online");
  const extensionsKnown = useExtensionPagesKnown();
  const boardKnown = useWorkspaceBoardSetting().enabled !== null;

  const byKey = new Map(all.map((p) => [p.k, p]));
  const pages = ordered(
    all.map((p) => p.k),
    order,
  )
    .filter((k) => k !== "settings")
    .map((k) => byKey.get(k)!);
  const resolvedStartKey = resolveStartPageKey(startKey, (k) => byKey.has(k));
  const listed = !resolvedStartKey || byKey.has(resolvedStartKey);
  const gone =
    !listed &&
    online &&
    startPageGone(startKey, false, {
      extensions: extensionsKnown || !slots,
      board: boardKnown,
      starred: starredKnown,
    }) === true;
  const pageName = (p: (typeof all)[number]) =>
    p.k.startsWith("p:") && p.title?.startsWith(`${p.label} · `) ? p.title : p.label;

  const starred = useStarredSetting();
  const autoOpenNeedsYou = useNeedsYouAutoOpen();
  const replyMotion = useReplyMotionSetting();
  const returnPosition = useMainChatReturnPosition();

  return (
    <Group title={t("settings-v2.section_main_chat")} anchor="start-page" collapsible>
      <Row
        anchor="open-on"
        label={
          <span className="inline-flex flex-wrap items-center gap-1.5">
            <span>{t("settings.start_page")}</span>
            <SettingMetaBadge kind={synced ? "synced" : "device"} />
          </span>
        }
        hint={
          gone
            ? t("settings.start_page_gone")
            : synced
              ? t("settings.start_page_hint")
              : t("settings.start_page_footer_local")
        }
        wrapHint
        stackOnNarrow
      >
        <SettingsSelect
          value={resolvedStartKey}
          options={[
            { value: "", label: t("settings.start_page_main") },
            ...pages.map((p) => ({ value: p.k, label: pageName(p) })),
            ...(!listed
              ? [
                  {
                    value: resolvedStartKey,
                    label: gone ? t("settings.start_page_unavailable") : t("settings.start_page_checking"),
                    disabled: true,
                  },
                ]
              : []),
          ]}
          onChange={(v) => void chooseStartPage(v)}
          ariaLabel={t("settings.start_page_open_on")}
        />
      </Row>

      <CompactRowHints.Provider value={false}>
        <div>
          <Row
            label={t("settings.reply_motion")}
            hint={t("settings.reply_motion_hint")}
            wrapHint
            anchor="reply-motion"
          >
            <Switch
              on={replyMotion}
              onChange={setReplyMotionEnabled}
              label={t("settings.reply_motion")}
            />
          </Row>
          <ReplyMotionPreview />
        </div>
      </CompactRowHints.Provider>

      <Row
        label={t("settings.starred_messages")}
        hint={t("settings.starred_messages_hint")}
        wrapHint
        anchor="starred-messages"
      >
        <Switch
          on={starred}
          onChange={(on) => {
            setStarredEnabled(on);
            if (on) showTurnedOnPage("starred");
          }}
          label={t("settings.starred_messages")}
        />
      </Row>

      <Row
        label={t("settings.needs_you_auto_open")}
        hint={t("settings.needs_you_auto_open_hint")}
        wrapHint
        stackOnNarrow
        anchor="needs-you-auto-open"
      >
        <Switch
          on={autoOpenNeedsYou}
          onChange={setNeedsYouAutoOpen}
          label={t("settings.needs_you_auto_open")}
        />
      </Row>

      <Row
        label={t("settings.main_chat_return_position")}
        hint={t("settings.main_chat_return_position_hint")}
        wrapHint
        stackOnNarrow
        anchor="main-chat-return-position"
      >
        <SettingsSelect
          value={returnPosition}
          options={[
            { value: "latest", label: t("settings.main_chat_return_latest") },
            { value: "restore", label: t("settings.main_chat_return_restore") },
          ]}
          onChange={(v) => setMainChatReturnPosition(v === "restore" ? "restore" : "latest")}
          ariaLabel={t("settings.main_chat_return_position")}
        />
      </Row>
    </Group>
  );
}

function AboutPersonaCard() {
  const openDesktopSettings =
    typeof window !== "undefined" ? window.personaDesktop?.openLocalSettings : undefined;

  return (
    <Group title={t("settings.about_persona")} anchor="about-persona" collapsible>
      {typeof openDesktopSettings === "function" && (
        <Row
          anchor="desktop-options"
          label={t("settings-desktop.open")}
          hint={t("settings-desktop.hint")}
          onClick={() => openDesktopSettings.call(window.personaDesktop)}
          wrapHint
        />
      )}
      <Row label={t("settings.source_code")} stackOnNarrow anchor="source-code">
        <a
          href="https://github.com/nwverse/persona"
          target="_blank"
          rel="noopener noreferrer"
          className="touch-hit break-all text-accent-ink underline underline-offset-2"
        >
          github.com/nwverse/persona
        </a>
      </Row>
      <PlacementUsageRows />
      <DevModeRows />
    </Group>
  );
}
