import { i18n } from '@kit.LocalizationKit';
import { supportedInterfaceLocale } from '../core/ClientLocale';
import { hasExtensionManagerFeature } from '../core/HubModules';
import { phoneHubUpdateMessage } from '../core/PhoneSettingsNavigation';
import type { OnboardingPersistenceState, OnboardingStepAction } from '../core/OnboardingReadiness';
import {
  defaultOnboardingPersistence,
  ONBOARDING_VIEW_STORAGE_KEY,
  parseOnboardingPersistence
} from '../core/OnboardingReadiness';
import { translationLanguageName } from '../core/ReplyTranslation';
import { resolveSettingsLabelKey } from '../core/ShellRouteState';
import {
  modifiedSettingsV2Categories,
  resolveSettingsV2AccessMode,
  resolveSettingsV2CategoryDestination,
  resolveSettingsV2HubBadge,
  searchSettingsV2,
  settingsV2CategoryMeta,
  settingsV2EntriesInCategory,
  settingsV2Sections,
  type SettingsV2AccessMode,
  type SettingsV2CategoryId,
  type SettingsV2CategoryMeta,
  type SettingsV2DeviceState,
  type SettingsV2EntryMeta,
  type SettingsV2GroupSection,
  type SettingsV2HubBadge,
  type SettingsV2SearchMatch,
  type SettingsV2SearchResults,
  type SettingsV2VisibilityContext
} from '../core/SettingsV2Registry';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { PersonaSectionLabel, PersonaStatusPill, type PersonaStatusTone } from '../design/NormalizedPrimitives';
import { PhoneSettingsRow, PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { deviceLook, DeviceLook } from '../models/DeviceLook';
import { machineOnline } from '../models/MachineDashboard';
import { MeetingPreferences, settingsMeetingRoleLabel } from '../models/MeetingPreferences';
import { replyTranslationStore, ReplyTranslationStore } from '../models/ReplyTranslationStore';
import { settingsV2StateStore, SettingsV2StateStore } from '../models/SettingsV2State';
import { ResourceRow, Wire } from '../models/Wire';
import { dictationPreference, DictationPreference } from '../platform/DictationPreference';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { phoneTextSize, PhoneTextSizePreference } from '../platform/PhoneTextSizePreference';
import { nativeTemplateStore, NativeTemplateStore } from '../platform/NativeTemplateStore';
import { partitionShortSettingsCategories, type ShortSettingsProjection } from '../core/NativeTemplates';
import { ShortSettingsMoreToggleRow } from './PhoneAgentSettingsPage';
import { ChecklistSettingsRow, OnboardingChecklist, saveOnboardingPersistence } from './OnboardingChecklist';
import { SavedPromptsSheet } from './SavedPromptsSheet';
import {
  AutonomyAutomationSettingsSection,
  OutboundSafetySettingsSection,
  RepositoriesSettingsPage,
  SkillsSettingsPage
} from './SettingsV2Subpages';

const AGENT_OPTIONS: string[] = [
  'phone_agent_followup',
  'phone_agent_folders',
  'phone_claude_config',
  'phone_codex_config',
  'phone_agy_config',
  'triage'
];

function languageDisplayName(tag: string): string {
  const locale = supportedInterfaceLocale(tag);
  return locale === 'zh-Hans' ? '简体中文' : locale === 'ja' ? '日本語' : 'English';
}

function currentLanguageSummary(model: ClientModel): string {
  if (model.language === 'default') {
    return tr('phone_settings_system_language').replace('{language}', languageDisplayName(i18n.getSystemLanguage()));
  }
  return languageDisplayName(model.language);
}

function categoryIcon(id: SettingsV2CategoryId): Resource {
  switch (id) {
    case 'general': return Symbols.gear;
    case 'appearance': return Symbols.appearance;
    case 'notifications': return $r('sys.symbol.bell');
    case 'assistant': return Symbols.persona;
    case 'memory': return $r('sys.symbol.lightbulb');
    case 'knowledge': return $r('sys.symbol.book');
    case 'automation': return Symbols.calendar;
    case 'safety': return $r('sys.symbol.checkmark_shield');
    case 'models': return $r('sys.symbol.square_stack_3d');
    case 'agents': return Symbols.agent;
    case 'repositories': return $r('sys.symbol.code');
    case 'skills': return $r('sys.symbol.wand_and_stars');
    case 'integrations': return Symbols.apps;
    case 'modules': return $r('sys.symbol.square_grid_2x2');
    case 'devices': return Symbols.machine;
    case 'hub': return $r('sys.symbol.link');
    case 'labs': return $r('sys.symbol.slider_horizontal_2');
  }
}

function categoryTint(id: SettingsV2CategoryId): ResourceColor {
  switch (id) {
    case 'appearance': return Colors.indigo;
    case 'notifications': return Colors.danger;
    case 'assistant':
    case 'knowledge':
    case 'safety':
    case 'models':
    case 'repositories':
    case 'labs':
      return Colors.ai;
    case 'memory':
    case 'automation':
    case 'skills':
      return Colors.working;
    case 'integrations':
    case 'hub':
      return Colors.positive;
    case 'modules':
    case 'devices':
      return Colors.teal;
    default:
      return Colors.iconAccent;
  }
}

function categoryWash(id: SettingsV2CategoryId): ResourceColor {
  switch (id) {
    case 'general': return Colors.needsWash;
    case 'appearance': return Colors.aiWash;
    case 'notifications': return Colors.dangerWash;
    case 'assistant':
    case 'knowledge':
    case 'safety':
    case 'models':
    case 'repositories':
    case 'labs':
      return Colors.aiWash;
    case 'memory':
    case 'automation':
    case 'skills':
      return Colors.workingWash;
    case 'integrations':
    case 'hub':
      return Colors.unreadWash;
    case 'modules':
    case 'devices':
      return Colors.tealWash;
    default:
      return Colors.control;
  }
}

function entryIcon(id: string): Resource {
  switch (id) {
    case 'models': return $r('sys.symbol.square_stack_3d');
    case 'assistant':
    case 'about_me':
    case 'phone_xiaoyi':
    case 'phone_look_avatar':
      return Symbols.persona;
    case 'repositories': return $r('sys.symbol.code');
    case 'skills': return $r('sys.symbol.wand_and_stars');
    case 'labs':
    case 'triage':
    case 'phone_agent_options':
    case 'phone_agent_folders':
    case 'phone_claude_config':
    case 'phone_codex_config':
    case 'phone_agy_config':
      return $r('sys.symbol.slider_horizontal_2');
    case 'standing_authorizations':
    case 'owner_approval':
    case 'privacy':
    case 'phone_default_permissions':
      return $r('sys.symbol.checkmark_shield');
    case 'assistant_watches': return $r('sys.symbol.eye');
    case 'saved_prompts':
    case 'storage':
    case 'ledger':
    case 'navigation_order':
      return $r('sys.symbol.doc_plaintext');
    case 'weekly_review':
    case 'phone_meeting_options':
    case 'schedules':
      return Symbols.calendar;
    case 'notifications':
    case 'assistant_notifications':
    case 'phone_native_alarms':
      return $r('sys.symbol.bell');
    case 'push_intercepts': return Symbols.muted;
    case 'urgent_calls': return $r('sys.symbol.waveform_circle');
    case 'integrations': return Symbols.apps;
    case 'sharing_links':
    case 'phone_hubs':
    case 'ssh':
      return $r('sys.symbol.link');
    case 'phone_agent_followup':
    case 'inbox_twin':
      return Symbols.inbox;
    case 'phone_live_screen':
    case 'machines':
      return $r('sys.symbol.desktop');
    case 'phone_health_reports': return $r('sys.symbol.heart');
    case 'phone_pairing': return $r('sys.symbol.qrcode');
    case 'about':
    case 'diagnostics':
      return $r('sys.symbol.info_circle');
    case 'phone_knowledge_selection':
      return $r('sys.symbol.book');
    case 'memory':
      return $r('sys.symbol.lightbulb');
    case 'phone_agent_layout': return Symbols.spaces;
    case 'launchers': return $r('sys.symbol.play_fill');
    case 'engine': return $r('sys.symbol.computer');
    case 'devices': return Symbols.device;
    case 'appearance':
    case 'phone_look_color':
    case 'phone_look_style':
    case 'phone_look_scheme':
    case 'phone_agent_templates':
      return Symbols.appearance;
    case 'phone_language_options': return $r('sys.symbol.textformat');
    case 'translation': return $r('sys.symbol.translate');
    case 'phone': return $r('sys.symbol.phone_doc');
    case 'managers': return Symbols.agents;
    case 'hub_update':
    case 'node_update':
      return Symbols.refresh;
    default: return Symbols.gear;
  }
}

function entryTint(id: string): ResourceColor {
  switch (id) {
    case 'notifications':
    case 'assistant_notifications':
    case 'urgent_calls':
    case 'push_intercepts':
    case 'phone_native_alarms':
    case 'phone_health_reports':
      return Colors.danger;
    case 'appearance':
    case 'phone_look_color':
    case 'phone_look_style':
    case 'phone_look_scheme':
    case 'phone_language_options':
      return Colors.indigo;
    case 'models':
    case 'repositories':
    case 'assistant':
    case 'phone_look_avatar':
    case 'labs':
    case 'standing_authorizations':
    case 'assistant_watches':
    case 'owner_approval':
    case 'saved_prompts':
    case 'weekly_review':
    case 'skills':
    case 'privacy':
    case 'phone_xiaoyi':
    case 'phone_default_permissions':
      return Colors.ai;
    case 'machines':
    case 'phone_live_screen':
    case 'ssh':
      return Colors.teal;
    case 'integrations':
    case 'phone_hubs':
      return Colors.positive;
    case 'phone_meeting_options':
    case 'schedules':
    case 'inbox_twin':
    case 'phone_knowledge_selection':
    case 'memory':
    case 'about_me':
    case 'phone_agent_layout':
    case 'navigation_order':
      return Colors.working;
    default:
      return Colors.iconAccent;
  }
}

function entryArtwork(id: string): Resource | undefined {
  switch (id) {
    case 'models': return $r('app.media.phone_settings_model');
    case 'assistant': return $r('app.media.phone_settings_profile');
    case 'phone_knowledge_selection': return $r('app.media.phone_settings_knowledge');
    case 'phone_meeting_options': return $r('app.media.phone_settings_meeting');
    case 'phone_language_options': return $r('app.media.phone_settings_language');
    case 'machines': return $r('app.media.phone_settings_machines');
    case 'phone_agent_options':
    case 'phone_agent_folders':
    case 'phone_claude_config':
    case 'phone_codex_config':
    case 'phone_agy_config':
      return $r('app.media.phone_settings_options');
    case 'triage': return $r('app.media.phone_settings_triage');
    case 'phone_agent_followup': return $r('app.media.phone_settings_followup');
    case 'phone_agent_layout': return $r('app.media.phone_settings_list');
    default: return undefined;
  }
}

function entryLabel(id: string, labelResolver: (page: string) => string): string {
  if (id === 'phone_agent_options') return tr('settings_agent_options_title');
  if (id === 'phone_agent_templates') return tr('native_templates_title');
  if (id === 'phone_language_options') return tr('phone_settings_language_dictation');
  if (id === 'models') return tr('phone_settings_models');
  if (id === 'assistant') return tr('phone_settings_profile');
  if (id === 'labs') return tr('labs_title');
  if (id === 'integrations') return tr('integrations_v2_title');
  if (id === 'repositories') return tr('repos_title');
  if (id === 'skills') return tr('skills_title');
  if (id === 'about_me') return tr('settings_v2_about_me_title');
  if (id === 'standing_authorizations') return tr('standing_auth_title');
  if (id === 'assistant_watches') return tr('assistant_watches_title');
  if (id === 'inbox_twin') return tr('inbox_twin_title');
  if (id === 'owner_approval') return tr('owner_approval_title');
  if (id === 'saved_prompts') return tr('saved_prompts_title');
  if (id === 'weekly_review') return tr('weekly_review_title');
  if (id === 'navigation_order') return tr('navigation_order_title');
  if (id === 'assistant_notifications') return tr('notif_center_title');
  if (id === 'push_intercepts') return tr('push_intercepts_title');
  if (id === 'urgent_calls') return tr('urgent_calls_title');
  if (id === 'appearance') return tr('phone_settings_display');
  if (id === 'phone_meeting_options') return tr('meetings');
  if (id === 'machines') return tr('phone_machines');
  if (id === 'phone_knowledge_selection') return tr(id);
  if ((AGENT_OPTIONS.includes(id) && id !== 'triage') || id === 'phone_agent_followup' || id === 'phone_agent_layout') {
    return tr(id);
  }
  return tr(labelResolver(id));
}

function buildVisibilityContext(model: ClientModel): SettingsV2VisibilityContext {
  const screenSharing = model.screenShareModuleAllowed() && model.machines.some((machine: ResourceRow): boolean => {
    const data = machine.data();
    return ['computer', 'browser'].some((service: string): boolean => {
      const capability = Wire.object(data, service);
      return Wire.bool(capability, 'enabled') && Wire.bool(capability, 'screen_sharing');
    });
  });
  return {
    pairedHub: !!model.profile.id && !model.demo,
    connected: model.connected && !!model.profile.id && !model.demo,
    features: model.features,
    hasExtensionManager: hasExtensionManagerFeature(model.features),
    isDemo: model.demo,
    hasScreenSharing: screenSharing,
    hasAlarms: canIUse('SystemCapability.Notification.ReminderAgent')
  };
}

function buildDeviceState(
  model: ClientModel,
  look: DeviceLook,
  translationStore: ReplyTranslationStore,
  dictation: DictationPreference,
  textSize: PhoneTextSizePreference
): SettingsV2DeviceState {
  const sshEnabled = model.ssh.configuration ? model.ssh.configuration.enabled === true : false;
  return {
    language: model.language,
    translationEnabled: translationStore.prefsLoaded && translationStore.prefs.enabled,
    dictationChoice: dictation.choice,
    startPageKey: model.startPageKey,
    appearance: model.appearance,
    style: model.style,
    accentId: look.accentId,
    density: look.density,
    textSizeChoice: textSize.choice,
    avatarId: look.avatarId,
    composerGlow: look.composerGlow,
    alerts: model.alerts,
    sshEnabled,
    phoneChatsEnabled: look.phoneChatsEnabled
  };
}

function entrySubtitle(
  id: string,
  model: ClientModel,
  meeting: MeetingPreferences,
  translationStore: ReplyTranslationStore,
  hubUpdateRaw: Record<string, Object>
): string {
  if (id === 'phone_hubs') {
    return tr(!model.connected
      ? 'offline'
      : model.ssh.phase === 'connected'
        ? 'phone_hub_connected_ssh'
        : 'phone_hub_connected');
  }
  if (id === 'hub_update') {
    const message = phoneHubUpdateMessage(
      Wire.text(hubUpdateRaw, 'state'),
      Wire.bool(Wire.object(hubUpdateRaw, 'latest'), 'newer'),
      Wire.text(hubUpdateRaw, 'channel')
    );
    return message ? tr(message) : Wire.text(hubUpdateRaw, 'version');
  }
  if (id === 'phone_meeting_options') {
    return meeting.ready ? tr(settingsMeetingRoleLabel(meeting.role)) : '';
  }
  if (id === 'phone_language_options') {
    return currentLanguageSummary(model);
  }
  if (id === 'phone_agent_templates') {
    return nativeTemplateStore.enabled ? (nativeTemplateStore.templateName || tr('native_template_item_console')) : '';
  }
  if (id === 'translation') {
    if (!translationStore.prefsLoaded) return '';
    return translationStore.prefs.enabled
      ? translationLanguageName(translationStore.prefs.target)
      : tr('settings_translation_subtitle_off');
  }
  if (id === 'machines') {
    const profile = model.profile;
    const roster = model.directoryMachines.filter((r: ResourceRow) =>
      r.group === profile.id && (!profile.manager || r.manager === profile.manager)
    );
    const machines = roster.length > 0 ? roster : model.machines;
    if (machines.length === 0 && !model.connected) return '';
    const onlineCount = machines.filter((r: ResourceRow) => machineOnline(r)).length;
    return tr('machine_online_ratio')
      .replace('{online}', String(onlineCount))
      .replace('{total}', String(machines.length));
  }
  return '';
}

function badgeToneForHub(badge: SettingsV2HubBadge): PersonaStatusTone {
  if (badge.tone === 'positive') return 'unread';
  if (badge.tone === 'working') return 'working';
  if (badge.tone === 'needs') return 'needs';
  if (badge.tone === 'danger') return 'danger';
  return 'neutral';
}

/**
 * Assistant scope banner displayed above assistant-scoped Settings v2 groups (`Intelligence`,
 * `Capabilities`) and inside assistant-scoped `SettingsV2CategoryView` pages.
 */
@ComponentV2
export struct SettingsV2ScopeBanner {
  @Require @Param model: ClientModel;
  @Param elevated: boolean = false;
  @Param showSwitcher: boolean = true;
  @Local private env: NativeEnvironment = nativeEnvironment;

  @Computed get managers(): ResourceRow[] {
    return this.model.listedManagers().filter((r: ResourceRow) => !r.isInstallingManager());
  }

  private currentManager(): ResourceRow | undefined {
    return this.managers.find((r: ResourceRow) => r.id === this.model.profile.manager);
  }

  private assistantName(): string {
    return this.currentManager()?.title || this.model.profile.name || tr('persona');
  }

  private scopeText(): string {
    if (!this.model.connected) {
      return tr('settings_v2_scope_offline');
    }
    if (this.managers.length > 1) {
      return tr('settings_v2_applies_to_named_assistant').replace('{name}', this.assistantName());
    }
    return tr('settings_v2_applies_to_assistant');
  }

  @Builder managerMenu(scope: string) {
    Menu() {
      ForEach(this.managers, (m: ResourceRow) => {
        MenuItem({ content: m.title || m.id })
          .selected(m.id === this.model.profile.manager)
          .selectIcon(true)
          .onClick(() => this.model.selectListedManager(m.id, scope))
          .id('settings_v2.manager.' + m.id)
      }, (m: ResourceRow) => m.id)
    }
  }

  build() {
    Row({ space: Tokens.spaceM }) {
      Stack({ alignContent: Alignment.BottomEnd }) {
        Text(this.assistantName().slice(0, 1))
          .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('badge'))
          .maxFontScale(Tokens.typeMaxScale('badge'))
          .fontWeight(FontWeight.Bold)
          .fontColor(Colors.onAction)
          .width(32)
          .height(32)
          .textAlign(TextAlign.Center)
          .backgroundColor(Colors.action)
          .borderRadius(Tokens.radiusCapsule)
        Circle()
          .width(9)
          .height(9)
          .fill(this.model.connected ? Colors.positive : Colors.secondary)
          .stroke(Colors.card(this.elevated))
          .strokeWidth(1.5)
      }
      .width(32)
      .height(32)
      .flexShrink(0)

      Column({ space: Tokens.spaceXxs }) {
        Text(this.assistantName())
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(600)
          .fontColor(Colors.ink)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
        Text(this.scopeText())
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
          .fontColor(this.model.connected ? Colors.secondary : Colors.needs)
          .maxLines(3)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }
      .layoutWeight(1)
      .alignItems(HorizontalAlign.Start)

      if (this.showSwitcher && this.managers.length > 0) {
        Button({ type: ButtonType.Normal }) {
          Row({ space: Tokens.spaceXs }) {
            Text(tr('phone_settings_switch'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.link)
              .maxLines(1)
            SymbolGlyph($r('sys.symbol.chevron_down'))
              .fontSize('12vp')
              .fontColor([Colors.secondary])
              .accessibilityLevel('no')
          }
          .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusCapsule)
          .constraintSize({ minHeight: Tokens.controlBar })
        }
        .buttonStyle(ButtonStyleMode.TEXTUAL)
        .padding(0)
        .backgroundColor(Color.Transparent)
        .accessibilityText(tr('phone_settings_switch') + ' · ' + this.assistantName())
        .bindMenu(this.managerMenu(this.model.scope()))
        .id('settings_v2.assistant_switch')
      }
    }
    .width('100%')
    .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
    .backgroundColor(Colors.card(this.elevated))
    .borderRadius(PhoneStyle.cardRadius)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.5),
      color: PhoneStyle.cardBorder(this.env.dark),
      radius: PhoneStyle.cardRadius
    })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .margin({ bottom: Tokens.spaceS })
    .id('settings_v2.scope_banner')
  }
}

/**
 * Multi-entry Settings v2 category subpage (`v2_category:<id>`) reusing native Harmony subpages
 * and `PhoneSettingsRow` widgets without duplicating settings forms.
 */
@ComponentV2
export struct SettingsV2CategoryView {
  @Require @Param model: ClientModel;
  @Require @Param category: SettingsV2CategoryId;
  @Param elevated: boolean = false;
  @Param label: (page: string) => string = resolveSettingsLabelKey;
  @Event onOpen: (page: string) => void = () => {};
  @Event onStartFirstChat: () => void = () => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private look: DeviceLook = deviceLook;
  @Local private translationStore: ReplyTranslationStore = replyTranslationStore;
  @Local private meeting: MeetingPreferences = new MeetingPreferences();
  @Local private v2Store: SettingsV2StateStore = settingsV2StateStore;
  @Local private savedPromptsOpen: boolean = false;
  @Local private checklistOpen: boolean = false;
  @Local private checklistRefreshRev: number = 0;
  @Local private onboardingPersistence: OnboardingPersistenceState = defaultOnboardingPersistence();
  private mounted: boolean = false;

  aboutToAppear(): void {
    this.mounted = true;
    this.meeting.open(this.model);
    this.v2Store.sync(this.model);
    this.loadOnboardingPersistence();
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.meeting.close();
  }

  @Monitor('model', 'model.profile', 'model.features', 'model.connected')
  onScopeChanged(): void {
    this.meeting.open(this.model);
    this.v2Store.sync(this.model);
    this.loadOnboardingPersistence();
  }

  private loadOnboardingPersistence(): void {
    this.onboardingPersistence = defaultOnboardingPersistence();
    if (!this.model.profile?.id || typeof this.model.captureView !== 'function') {
      this.checklistRefreshRev++;
      return;
    }
    this.model.captureView(ONBOARDING_VIEW_STORAGE_KEY).read().then((raw: string) => {
      if (this.mounted) {
        this.onboardingPersistence = parseOnboardingPersistence(raw);
        this.checklistRefreshRev++;
      }
    }).catch(() => {});
  }

  private handleChecklistAction(action: OnboardingStepAction): void {
    this.checklistOpen = false;
    if (action === 'hub') this.openEntry('phone_hubs');
    else if (action === 'devices') this.openEntry('machines');
    else if (action === 'notifications') this.openEntry('notifications');
    else if (action === 'models') this.openEntry('models');
    else if (action === 'first_chat') this.onStartFirstChat();
  }

  private openEntry(id: string): void {
    if (id === 'saved_prompts') {
      Haptics.selection();
      this.savedPromptsOpen = true;
      return;
    }
    this.onOpen(id);
  }

  @Computed get meta(): SettingsV2CategoryMeta | undefined {
    return settingsV2CategoryMeta(this.category);
  }

  @Computed get entries(): SettingsV2EntryMeta[] {
    return settingsV2EntriesInCategory(this.category, buildVisibilityContext(this.model));
  }

  @Builder savedPromptsSheetBuilder() {
    SavedPromptsSheet({
      model: this.model,
      leadingMark: 'navigationClose',
      canInsertToChat: this.model.isChat(),
      onInsertPrompt: () => {
        if (this.model.isChat()) {
          this.savedPromptsOpen = false;
        }
      },
      onClose: () => {
        this.savedPromptsOpen = false;
      }
    })
  }

  @Builder onboardingChecklistSheetBuilder() {
    OnboardingChecklist({
      model: this.model,
      fromSettings: true,
      inlineDocked: false,
      persistence: this.onboardingPersistence,
      onStepAction: (action: OnboardingStepAction) => this.handleChecklistAction(action),
      onDismiss: () => { this.checklistOpen = false; },
      onComplete: () => {
        const next: OnboardingPersistenceState = {
          dismissed: true,
          completedAt: Date.now(),
          acknowledgedNotificationStep: true,
          phase: 'closed'
        };
        this.onboardingPersistence = next;
        this.checklistOpen = false;
        saveOnboardingPersistence(this.model, next)
          .then(() => { this.checklistRefreshRev++; })
          .catch(() => {});
      },
      onClose: () => { this.checklistOpen = false; this.checklistRefreshRev++; }
    })
  }

  build() {
    Stack() {
      if (this.category === 'repositories') {
        Column({ space: 0 }) {
          SettingsV2ScopeBanner({ model: this.model, elevated: this.elevated, showSwitcher: true })
            .padding({ left: PhoneStyle.page, right: PhoneStyle.page, top: Tokens.spaceM })
          RepositoriesSettingsPage({ model: this.model, elevated: this.elevated })
            .layoutWeight(1)
        }
        .width('100%')
        .height('100%')
        .backgroundColor(Colors.listGroup(this.elevated))
        .id('settings_v2.category.repositories')
      } else if (this.category === 'skills') {
        Column({ space: 0 }) {
          SettingsV2ScopeBanner({ model: this.model, elevated: this.elevated, showSwitcher: true })
            .padding({ left: PhoneStyle.page, right: PhoneStyle.page, top: Tokens.spaceM })
          SkillsSettingsPage({
            model: this.model,
            elevated: this.elevated,
            onOpenSavedPrompts: () => {
              this.savedPromptsOpen = true;
            }
          })
            .layoutWeight(1)
        }
        .width('100%')
        .height('100%')
        .backgroundColor(Colors.listGroup(this.elevated))
        .id('settings_v2.category.skills')
      } else {
        List({ space: Tokens.spaceM }) {
          if (this.meta?.assistantScoped) {
            ListItem() {
              SettingsV2ScopeBanner({ model: this.model, elevated: this.elevated, showSwitcher: true })
            }
          }

          if (this.category === 'assistant' && !this.model.demo) {
            ListItem() {
              ChecklistSettingsRow({
                model: this.model,
                elevated: this.elevated,
                refreshRevision: this.checklistRefreshRev,
                onOpen: () => {
                  this.loadOnboardingPersistence();
                  this.checklistOpen = true;
                }
              })
            }
          }

          if (this.meta?.hintKey) {
            ListItem() {
              Text(tr(this.meta.hintKey))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor(Colors.secondary)
                .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
                .width('100%')
            }
          }

          ListItem() {
            Column() {
              ForEach(this.entries, (entry: SettingsV2EntryMeta, ix: number) => {
                PhoneSettingsRow({
                  elevated: this.elevated,
                  label: entryLabel(entry.id, this.label),
                  detail: entrySubtitle(entry.id, this.model, this.meeting, this.translationStore, this.v2Store.hubUpdateRaw),
                  symbol: entryIcon(entry.id),
                  artwork: entryArtwork(entry.id),
                  tint: entryTint(entry.id),
                  identity: 'settings_v2.entry.' + entry.id,
                  last: ix === this.entries.length - 1,
                  action: () => this.openEntry(entry.routePage || entry.id)
                })
              }, (entry: SettingsV2EntryMeta) => entry.id + ':' + String(this.entries.length) + ':' +
                entrySubtitle(entry.id, this.model, this.meeting, this.translationStore, this.v2Store.hubUpdateRaw))
            }
            .width('100%')
            .clip(true)
            .backgroundColor(Colors.card(this.elevated))
            .borderRadius(PhoneStyle.cardRadius)
            .border({
              width: PhoneStyle.surfaceEdgeWidth(0.5),
              color: PhoneStyle.cardBorder(this.env.dark),
              radius: PhoneStyle.cardRadius
            })
            .shadow(PhoneStyle.cardElevation(this.env.dark))
          }

          if (this.category === 'safety' && this.model.connected && !this.model.demo) {
            ListItem() {
              OutboundSafetySettingsSection({ model: this.model, elevated: this.elevated })
            }
          }

          if (this.category === 'automation' && this.model.connected && !this.model.demo) {
            ListItem() {
              AutonomyAutomationSettingsSection({ model: this.model, elevated: this.elevated })
            }
          }
        }
        .cachedCount(5)
        .scrollBar(BarState.Off)
        .contentEndOffset(36)
        .width('100%')
        .height('100%')
        .padding({ left: PhoneStyle.page, right: PhoneStyle.page, top: Tokens.spaceM, bottom: Tokens.spaceM })
        .backgroundColor(Colors.listGroup(this.elevated))
        .id('settings_v2.category.' + this.category)
      }

      Column().width(0).height(0).bindSheet($$this.savedPromptsOpen, this.savedPromptsSheetBuilder(), {
        height: SheetSize.LARGE,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground
      })
      Column().width(0).height(0).bindSheet($$this.checklistOpen, this.onboardingChecklistSheetBuilder(), {
        height: SheetSize.LARGE,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground
      })
    }
    .width('100%')
    .height('100%')
  }
}

/**
 * Native Settings v2 Home shell: top search + `Modified only` filter + 4 flat canonical groups
 * (`Preferences`, `Intelligence`, `Capabilities`, `System`), assistant scope context, Hub badge,
 * and modified indicators.
 */
@ComponentV2
export struct SettingsV2Home {
  @Require @Param model: ClientModel;
  @Param elevated: boolean = false;
  @Param initialQuery: string = '';
  @Param showDismissSearch: boolean = false;
  @Param label: (page: string) => string = resolveSettingsLabelKey;
  @Event onOpen: (page: string) => void = () => {};
  @Event onStartFirstChat: () => void = () => {};
  @Event onPair: () => void = () => {};
  @Event onDemo: () => void = () => {};
  @Event onExitDemo: () => void = () => {};
  @Event onQueryChange: (query: string) => void = () => {};
  @Event onDismissSearch: () => void = () => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private look: DeviceLook = deviceLook;
  @Local private translationStore: ReplyTranslationStore = replyTranslationStore;
  @Local private dictation: DictationPreference = dictationPreference;
  @Local private textSize: PhoneTextSizePreference = phoneTextSize;
  @Local private meeting: MeetingPreferences = new MeetingPreferences();
  @Local private v2Store: SettingsV2StateStore = settingsV2StateStore;
  @Local private templateStore: NativeTemplateStore = nativeTemplateStore;
  @Local private moreSettingsExpanded: boolean = false;
  @Local private query: string = '';
  @Local private modifiedOnly: boolean = false;
  @Local private pressedCatId: string = '';
  @Local private checklistOpen: boolean = false;
  @Local private checklistRefreshRev: number = 0;
  @Local private savedPromptsOpen: boolean = false;
  @Local private onboardingPersistence: OnboardingPersistenceState = defaultOnboardingPersistence();
  private searchField: TextInputController = new TextInputController();
  private searchFocused: boolean = false;
  private mounted: boolean = false;

  aboutToAppear(): void {
    this.mounted = true;
    this.query = this.initialQuery;
    this.meeting.open(this.model);
    this.v2Store.sync(this.model);
    this.loadOnboardingPersistence();
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.setSearchFocused(false);
    this.meeting.close();
  }

  @Monitor('model', 'model.profile', 'model.features', 'model.connected', 'model.assistantSettingsRevision')
  onScopeOrConfigChanged(): void {
    this.meeting.open(this.model);
    this.v2Store.sync(this.model);
    this.loadOnboardingPersistence();
  }

  private setSearchFocused(focused: boolean): void {
    if (this.searchFocused === focused) return;
    this.searchFocused = focused;
    if (focused) {
      this.env.enterTextInput();
    } else {
      this.env.leaveTextInput();
    }
  }

  private restoreSearchFocus(): void {
    const current = this.initialQuery;
    if (!this.elevated || !current.trim()) return;
    const ui = this.getUIContext();
    setTimeout(() => {
      if (!this.mounted || current !== this.query) return;
      try {
        ui.getFocusController().requestFocus('settings_v2.search');
      } catch (_) {}
      this.searchField.caretPosition(this.query.length);
    }, 0);
  }

  private loadOnboardingPersistence(): void {
    this.onboardingPersistence = defaultOnboardingPersistence();
    if (!this.model.profile?.id || typeof this.model.captureView !== 'function') {
      this.checklistRefreshRev++;
      return;
    }
    this.model.captureView(ONBOARDING_VIEW_STORAGE_KEY).read().then((raw: string) => {
      if (this.mounted) {
        this.onboardingPersistence = parseOnboardingPersistence(raw);
        this.checklistRefreshRev++;
      }
    }).catch(() => {});
  }

  private handleChecklistAction(action: OnboardingStepAction): void {
    this.checklistOpen = false;
    if (action === 'hub') this.openEntry('phone_hubs');
    else if (action === 'devices') this.openEntry('machines');
    else if (action === 'notifications') this.openEntry('notifications');
    else if (action === 'models') this.openEntry('models');
    else if (action === 'first_chat') this.onStartFirstChat();
  }

  private openEntry(id: string): void {
    this.searchField.stopEditing();
    this.setSearchFocused(false);
    if (id === 'saved_prompts') {
      Haptics.selection();
      this.savedPromptsOpen = true;
      return;
    }
    this.onOpen(id);
  }

  private openCategory(category: SettingsV2CategoryId): void {
    const target = resolveSettingsV2CategoryDestination(category, this.visibilityContext);
    this.openEntry(target.page);
  }

  @Computed get accessMode(): SettingsV2AccessMode {
    return resolveSettingsV2AccessMode(!!this.model.profile.id, this.model.demo, this.model.connected);
  }

  @Computed get visibilityContext(): SettingsV2VisibilityContext {
    return buildVisibilityContext(this.model);
  }

  @Computed get modifiedCategories(): Set<SettingsV2CategoryId> {
    return modifiedSettingsV2Categories(
      this.v2Store.snapshotFor(this.model),
      buildDeviceState(this.model, this.look, this.translationStore, this.dictation, this.textSize)
    );
  }

  @Computed get sections(): SettingsV2GroupSection[] {
    return settingsV2Sections(this.visibilityContext, this.modifiedOnly, this.modifiedCategories);
  }

  @Computed get shortSettingsProjection(): ShortSettingsProjection<SettingsV2CategoryMeta> {
    return partitionShortSettingsCategories<SettingsV2CategoryMeta>(this.sections);
  }

  @Computed get searchResults(): SettingsV2SearchResults {
    return searchSettingsV2(this.query, this.visibilityContext, (key: string): string => tr(key));
  }

  private hubBadge(): SettingsV2HubBadge {
    const raw = this.v2Store.hubUpdateRaw;
    const message = phoneHubUpdateMessage(
      Wire.text(raw, 'state'),
      Wire.bool(Wire.object(raw, 'latest'), 'newer'),
      Wire.text(raw, 'channel')
    );
    return resolveSettingsV2HubBadge(
      this.v2Store.hubUpdateFor(this.model),
      this.model.connected,
      message,
      (key: string): string => tr(key)
    );
  }

  private firstScopedGroupId(): string {
    const found = this.sections.find((sec: SettingsV2GroupSection) => sec.group.assistantScoped);
    return found ? found.group.id : '';
  }

  @Builder savedPromptsSheetBuilder() {
    SavedPromptsSheet({
      model: this.model,
      leadingMark: 'navigationClose',
      canInsertToChat: this.model.isChat(),
      onInsertPrompt: () => {
        if (this.model.isChat()) {
          this.savedPromptsOpen = false;
        }
      },
      onClose: () => {
        this.savedPromptsOpen = false;
      }
    })
  }

  @Builder onboardingChecklistSheetBuilder() {
    OnboardingChecklist({
      model: this.model,
      fromSettings: true,
      inlineDocked: false,
      persistence: this.onboardingPersistence,
      onStepAction: (action: OnboardingStepAction) => this.handleChecklistAction(action),
      onDismiss: () => { this.checklistOpen = false; },
      onComplete: () => {
        const next: OnboardingPersistenceState = {
          dismissed: true,
          completedAt: Date.now(),
          acknowledgedNotificationStep: true,
          phase: 'closed'
        };
        this.onboardingPersistence = next;
        this.checklistOpen = false;
        saveOnboardingPersistence(this.model, next)
          .then(() => { this.checklistRefreshRev++; })
          .catch(() => {});
      },
      onClose: () => { this.checklistOpen = false; this.checklistRefreshRev++; }
    })
  }

  @Builder categoryRow(cat: SettingsV2CategoryMeta, isLast: boolean) {
    Column() {
      Row({ space: Tokens.spaceM }) {
        Stack({ alignContent: Alignment.Center }) {
          SymbolGlyph(categoryIcon(cat.id))
            .fontSize(Colors.styleID === 'beautiful' ? '17vp' : '19vp')
            .fontColor([Colors.styleID === 'beautiful' ? categoryTint(cat.id) : Colors.link])
            .accessibilityLevel('no')
        }
        .width(Colors.styleID === 'beautiful' ? 34 : 26)
        .height(Colors.styleID === 'beautiful' ? 34 : 26)
        .borderRadius(Tokens.radiusControl)
        .backgroundColor(Colors.styleID === 'beautiful' ? categoryWash(cat.id) : Color.Transparent)
        .flexShrink(0)

        Column({ space: Tokens.spaceXxs }) {
          Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
            Text(tr(cat.titleKey))
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
              .margin({ right: Tokens.spaceSm })
            if (this.modifiedCategories.has(cat.id)) {
              Circle()
                .width(6)
                .height(6)
                .fill(Colors.action)
                .id('settings_v2.modified_dot.' + cat.id)
            }
          }
          if (!this.elevated) {
            Text(tr(cat.hintKey))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
              .fontColor(Colors.secondary)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
          }
        }
        .layoutWeight(1)
        .alignItems(HorizontalAlign.Start)

        if (cat.isHubRow) {
          PersonaStatusPill({
            tone: badgeToneForHub(this.hubBadge()),
            label: this.hubBadge().label,
            showDot: this.hubBadge().hasDot,
            identity: 'settings_v2.hub_badge'
          })
        }

        SymbolGlyph($r('sys.symbol.chevron_right'))
          .fontSize(String(PhoneStyle.scaledMetric(14, 17, this.env.fontScale)) + 'vp')
          .fontColor([Colors.secondary])
          .accessibilityLevel('no')
      }
      .width('100%')
      .constraintSize({ minHeight: PhoneStyle.groupedRowHeight(this.env.fontScale) })
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })

      if (!isLast) {
        Divider()
          .color(Colors.divider)
          .strokeWidth(Tokens.divider)
          .margin({ left: Colors.styleID === 'beautiful' ? 58 : 50 })
      }
    }
    .width('100%')
    .backgroundColor(this.pressedCatId === cat.id ? Colors.pressOverlay : Colors.card(this.elevated))
    .onTouch((event: TouchEvent) => {
      if (event.type === TouchType.Down) this.pressedCatId = cat.id;
      else if (event.type === TouchType.Up || event.type === TouchType.Cancel) {
        if (this.pressedCatId === cat.id) this.pressedCatId = '';
      }
    })
    .accessibilityGroup(true)
    .accessibilityText(
      tr(cat.titleKey) +
      (this.modifiedCategories.has(cat.id) ? ' · ' + tr('settings_v2_modified_badge') : '') +
      (cat.isHubRow ? ' · ' + this.hubBadge().label : '')
    )
    .accessibilityDescription(tr(cat.hintKey))
    .onClick(() => {
      Haptics.tap();
      this.openCategory(cat.id);
    })
    .id('settings_v2.cat.' + cat.id)
  }

  @Builder searchToolbar() {
    Column({ space: Tokens.spaceS }) {
      Row({ space: Tokens.spaceS }) {
        Row({ space: Tokens.spaceS }) {
          SymbolGlyph(Symbols.search)
            .fontSize('17vp')
            .fontColor([Colors.secondary])
            .accessibilityLevel('no')

          TextInput({ text: this.query, placeholder: tr('settings_v2_search_placeholder'), controller: this.searchField })
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .placeholderFont({ size: Tokens.typeSize('bodyUi', this.env.isCompactSlab) })
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding(0)
            .layoutWeight(1)
            .backgroundColor(Color.Transparent)
            .cancelButton({ style: CancelButtonStyle.INVISIBLE })
            .enterKeyType(EnterKeyType.Search)
            .enableKeyboardOnFocus(true)
            .onAppear(() => this.restoreSearchFocus())
            .onEditChange((isEditing: boolean) => this.setSearchFocused(isEditing))
            .onSubmit(() => {
              this.searchField.stopEditing();
              this.setSearchFocused(false);
            })
            .onChange((value: string) => {
              this.query = value;
              this.onQueryChange(value);
            })
            .accessibilityText(tr('settings_v2_search_a11y'))
            .id('settings_v2.search')

          if (this.query.length > 0) {
            Button({ type: ButtonType.Circle }) {
              SymbolGlyph($r('sys.symbol.xmark'))
                .fontSize('13vp')
                .fontColor([Colors.secondary])
                .accessibilityLevel('no')
            }
            .width(Tokens.controlBar)
            .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
            .padding(0)
            .backgroundColor(Color.Transparent)
            .accessibilityText(tr('settings_v2_clear_search'))
            .onClick(() => {
              Haptics.tap();
              this.query = '';
              this.onQueryChange('');
              try {
                this.getUIContext().getFocusController().requestFocus('settings_v2.search');
              } catch (_) {}
              this.searchField.caretPosition(0);
            })
            .id('settings_v2.search.clear')
          }
        }
        .padding({ left: Tokens.spaceM, right: this.query.length > 0 ? Tokens.spaceXs : Tokens.spaceM })
        .layoutWeight(1)
        .borderRadius(Tokens.radiusCapsule)
        .backgroundColor(this.elevated ? Colors.sheetControl : Colors.control)
        .border({
          width: PhoneStyle.surfaceEdgeWidth(0.5),
          color: PhoneStyle.cardBorder(this.env.dark),
          radius: Tokens.radiusCapsule
        })

        if (this.showDismissSearch && this.query.trim().length > 0) {
          Button({ type: ButtonType.Circle }) {
            SymbolGlyph($r('sys.symbol.xmark'))
              .fontSize('15vp')
              .fontColor([Colors.ink])
              .accessibilityLevel('no')
          }
          .width(Tokens.controlBar)
          .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
          .padding(0)
          .backgroundColor(Colors.card(this.elevated))
          .accessibilityText(tr('close'))
          .onClick(() => {
            this.searchField.stopEditing();
            this.setSearchFocused(false);
            this.onDismissSearch();
          })
          .id('settings_v2.close')
        }
      }
      .width('100%')

      if (!this.query.trim()) {
        Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
          Button({ type: ButtonType.Normal }) {
            Row({ space: Tokens.spaceSm }) {
              SymbolGlyph(Symbols.filter)
                .fontSize('14vp')
                .fontColor([this.modifiedOnly ? Colors.onAction : Colors.secondary])
                .accessibilityLevel('no')
              Text(tr('settings_v2_modified_only'))
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(this.modifiedOnly ? Colors.onAction : Colors.ink)
                .maxLines(1)
              if (this.modifiedCategories.size > 0) {
                Text(String(this.modifiedCategories.size))
                  .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontFeature(Tokens.tabularNumerals)
                  .fontColor(this.modifiedOnly ? Colors.onAction : Colors.secondary)
                  .maxLines(1)
              }
            }
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
            .constraintSize({ minHeight: Tokens.controlBar })
          }
          .buttonStyle(ButtonStyleMode.TEXTUAL)
          .padding(0)
          .borderRadius(Tokens.radiusCapsule)
          .backgroundColor(this.modifiedOnly ? Colors.action : Colors.card(this.elevated))
          .border({
            width: PhoneStyle.surfaceEdgeWidth(0.5),
            color: this.modifiedOnly ? Colors.action : PhoneStyle.cardBorder(this.env.dark),
            radius: Tokens.radiusCapsule
          })
          .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
          .accessibilityText(tr('settings_v2_modified_only'))
          .accessibilitySelected(this.modifiedOnly)
          .onClick(() => {
            Haptics.selection();
            this.modifiedOnly = !this.modifiedOnly;
          })
          .id('settings_v2.modified_toggle')
        }
        .width('100%')
      }
    }
    .width('100%')
    .margin({ bottom: Tokens.spaceXs })
  }

  @Builder searchResultsView(results: SettingsV2SearchResults) {
    if (results.categories.length === 0 && results.entries.length === 0) {
      ListItem() {
        Text(tr('settings_v2_no_results'))
          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.secondary)
          .width('100%')
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.card(this.elevated))
          .borderRadius(PhoneStyle.cardRadius)
          .border({
            width: PhoneStyle.surfaceEdgeWidth(0.5),
            color: PhoneStyle.cardBorder(this.env.dark),
            radius: PhoneStyle.cardRadius
          })
          .id('settings_v2.no_results')
      }
    } else {
      if (results.categories.length > 0) {
        ListItem() {
          Column() {
            PersonaSectionLabel({ text: tr('settings_v2_categories_section') })
            Column() {
              ForEach(results.categories, (cat: SettingsV2CategoryMeta, ix: number) => {
                this.categoryRow(cat, ix === results.categories.length - 1)
              }, (cat: SettingsV2CategoryMeta) => 'search_cat:' + cat.id + ':' + String(results.categories.length) + ':' + String(this.modifiedCategories.has(cat.id)))
            }
            .width('100%')
            .clip(true)
            .backgroundColor(Colors.card(this.elevated))
            .borderRadius(PhoneStyle.cardRadius)
            .border({
              width: PhoneStyle.surfaceEdgeWidth(0.5),
              color: PhoneStyle.cardBorder(this.env.dark),
              radius: PhoneStyle.cardRadius
            })
            .shadow(PhoneStyle.cardElevation(this.env.dark))
          }
          .width('100%')
        }
      }

      if (results.entries.length > 0) {
        ListItem() {
          Column() {
            PersonaSectionLabel({ text: tr('settings_v2_settings_section') })
            Column() {
              ForEach(results.entries, (match: SettingsV2SearchMatch, ix: number) => {
                PhoneSettingsRow({
                  elevated: this.elevated,
                  label: entryLabel(match.entry.id, this.label),
                  detail: tr(settingsV2CategoryMeta(match.entry.category)?.titleKey || ''),
                  symbol: entryIcon(match.entry.id),
                  artwork: entryArtwork(match.entry.id),
                  tint: entryTint(match.entry.id),
                  identity: 'settings_v2.search_entry.' + match.entry.id,
                  last: ix === results.entries.length - 1,
                  action: () => this.openEntry(match.routePage)
                })
              }, (match: SettingsV2SearchMatch) => 'search_entry:' + match.entry.id + ':' + String(results.entries.length))
            }
            .width('100%')
            .clip(true)
            .backgroundColor(Colors.card(this.elevated))
            .borderRadius(PhoneStyle.cardRadius)
            .border({
              width: PhoneStyle.surfaceEdgeWidth(0.5),
              color: PhoneStyle.cardBorder(this.env.dark),
              radius: PhoneStyle.cardRadius
            })
            .shadow(PhoneStyle.cardElevation(this.env.dark))
          }
          .width('100%')
        }
      }
    }
  }

  @Builder private unpairedPairButton() {
    Button(tr('craft_onboarding_action_pair_hub'), { type: ButtonType.Capsule })
      .width('100%')
      .constraintSize({ minHeight: Tokens.controlBar, minWidth: Tokens.controlBar })
      .backgroundColor(Colors.action)
      .fontColor(Colors.onAction)
      .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('buttonPrimary'))
      .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
      .fontWeight(FontWeight.Medium)
      .accessibilityText(tr('craft_onboarding_action_pair_hub'))
      .onClick(() => {
        Haptics.tap();
        this.onPair();
      })
      .id('settings_v2.unpaired.pair')
  }

  @Builder private unpairedDemoButton() {
    Button(tr('phone_local_demo'), { type: ButtonType.Capsule })
      .width('100%')
      .attributeModifier(ButtonStyles.secondaryFor(this.env.isCompactSlab))
      .constraintSize({ minHeight: Tokens.controlBar, minWidth: Tokens.controlBar })
      .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('buttonSecondary'))
      .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
      .accessibilityText(tr('phone_local_demo'))
      .onClick(() => {
        Haptics.tap();
        this.onDemo();
      })
      .id('settings_v2.unpaired.demo')
  }

  @Builder private demoPairButton() {
    Button(tr('leave_demo'), { type: ButtonType.Capsule })
      .width('100%')
      .constraintSize({ minHeight: Tokens.controlBar, minWidth: Tokens.controlBar })
      .backgroundColor(Colors.action)
      .fontColor(Colors.onAction)
      .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('buttonPrimary'))
      .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
      .fontWeight(FontWeight.Medium)
      .accessibilityText(tr('leave_demo'))
      .onClick(() => {
        Haptics.tap();
        this.onPair();
      })
      .id('settings_v2.demo.pair')
  }

  @Builder private demoExitButton() {
    Button(tr('demo_mode_exit'), { type: ButtonType.Capsule })
      .width('100%')
      .attributeModifier(ButtonStyles.secondaryFor(this.env.isCompactSlab))
      .constraintSize({ minHeight: Tokens.controlBar, minWidth: Tokens.controlBar })
      .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('buttonSecondary'))
      .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
      .accessibilityText(tr('demo_mode_exit'))
      .onClick(() => {
        Haptics.tap();
        this.onExitDemo();
      })
      .id('settings_v2.demo.exit')
  }

  @Builder unpairedCard() {
    Column({ space: Tokens.spaceM }) {
      Row({ space: Tokens.spaceM }) {
        Stack({ alignContent: Alignment.Center }) {
          SymbolGlyph($r('sys.symbol.qrcode'))
            .fontSize('18vp')
            .fontColor([Colors.ai])
            .accessibilityLevel('no')
        }
        .width(34)
        .height(34)
        .borderRadius(Tokens.radiusControl)
        .backgroundColor(Colors.aiWash)
        .flexShrink(0)

        Column({ space: Tokens.spaceXxs }) {
          Text(tr('phone_connect_hub'))
            .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontWeight(600)
            .fontColor(Colors.ink)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
          Text(tr('settings_v2_unpaired_hint'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .fontColor(Colors.secondary)
            .maxLines(4)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .layoutWeight(1)
        .alignItems(HorizontalAlign.Start)
      }
      .width('100%')

      if (this.env.fontScale >= 1.3 || this.env.isCompactSlab) {
        Column({ space: Tokens.spaceS }) {
          this.unpairedPairButton()
          this.unpairedDemoButton()
        }
        .width('100%')
      } else {
        Row({ space: Tokens.spaceS }) {
          Row() { this.unpairedPairButton() }.layoutWeight(1)
          Row() { this.unpairedDemoButton() }.layoutWeight(1)
        }
        .width('100%')
      }
    }
    .width('100%')
    .padding(Tokens.spaceM)
    .backgroundColor(Colors.card(this.elevated))
    .borderRadius(PhoneStyle.cardRadius)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.5),
      color: PhoneStyle.cardBorder(this.env.dark),
      radius: PhoneStyle.cardRadius
    })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .id('settings_v2.unpaired_card')
  }

  @Builder demoCard() {
    Column({ space: Tokens.spaceM }) {
      Row({ space: Tokens.spaceM }) {
        Stack({ alignContent: Alignment.Center }) {
          SymbolGlyph($r('sys.symbol.wand_and_stars'))
            .fontSize('18vp')
            .fontColor([Colors.working])
            .accessibilityLevel('no')
        }
        .width(34)
        .height(34)
        .borderRadius(Tokens.radiusControl)
        .backgroundColor(Colors.workingWash)
        .flexShrink(0)

        Column({ space: Tokens.spaceXxs }) {
          Row({ space: Tokens.spaceS }) {
            Text(tr('local_demo'))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontWeight(600)
              .fontColor(Colors.ink)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
            PersonaStatusPill({
              tone: 'working',
              label: tr('widget_demo_badge'),
              showDot: false,
              identity: 'settings_v2.demo_badge'
            })
          }
          Text(tr('settings_v2_demo_hint'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .fontColor(Colors.secondary)
            .maxLines(4)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .layoutWeight(1)
        .alignItems(HorizontalAlign.Start)
      }
      .width('100%')

      if (this.env.fontScale >= 1.3 || this.env.isCompactSlab) {
        Column({ space: Tokens.spaceS }) {
          this.demoPairButton()
          this.demoExitButton()
        }
        .width('100%')
      } else {
        Row({ space: Tokens.spaceS }) {
          Row() { this.demoPairButton() }.layoutWeight(1)
          Row() { this.demoExitButton() }.layoutWeight(1)
        }
        .width('100%')
      }
    }
    .width('100%')
    .padding(Tokens.spaceM)
    .backgroundColor(Colors.card(this.elevated))
    .borderRadius(PhoneStyle.cardRadius)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.5),
      color: PhoneStyle.cardBorder(this.env.dark),
      radius: PhoneStyle.cardRadius
    })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .id('settings_v2.demo_card')
  }

  build() {
    Stack() {
      List({ space: Tokens.spaceM }) {
        ListItem() {
          this.searchToolbar()
        }

        if (this.query.trim()) {
          this.searchResultsView(this.searchResults)
        } else {
          if (!this.modifiedOnly) {
            if (this.accessMode === 'unpaired') {
              ListItem() {
                this.unpairedCard()
              }
            } else if (this.accessMode === 'demo') {
              ListItem() {
                this.demoCard()
              }
            } else {
              ListItem() {
                ChecklistSettingsRow({
                  model: this.model,
                  elevated: this.elevated,
                  refreshRevision: this.checklistRefreshRev,
                  onOpen: () => {
                    this.loadOnboardingPersistence();
                    this.checklistOpen = true;
                  }
                })
              }
            }
          }

          if (this.modifiedOnly && this.sections.length === 0) {
            ListItem() {
              Column({ space: Tokens.spaceM }) {
                Text(tr('settings_v2_no_modified'))
                  .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.secondary)
                  .textAlign(TextAlign.Center)
                Button(tr('settings_v2_show_all'), { type: ButtonType.Normal })
                  .attributeModifier(ButtonStyles.secondaryFor(this.env.isCompactSlab))
                  .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .constraintSize({ minHeight: Tokens.controlBar, minWidth: Tokens.controlBar })
                  .accessibilityText(tr('settings_v2_show_all'))
                  .onClick(() => {
                    Haptics.tap();
                    this.modifiedOnly = false;
                  })
                  .id('settings_v2.show_all')
              }
              .width('100%')
              .padding(Tokens.spaceXl)
              .alignItems(HorizontalAlign.Center)
              .backgroundColor(Colors.card(this.elevated))
              .borderRadius(PhoneStyle.cardRadius)
              .border({
                width: PhoneStyle.surfaceEdgeWidth(0.5),
                color: PhoneStyle.cardBorder(this.env.dark),
                radius: PhoneStyle.cardRadius
              })
            }
          } else if (this.templateStore.shortSettings && !this.modifiedOnly) {
            if (this.look.phoneChatsEnabled && this.elevated && this.model.profile.id && !this.model.demo) {
              ListItem() {
                Column() {
                  this.categoryRow({
                    id: 'labs',
                    group: 'system',
                    titleKey: 'settings_v2_cat_labs',
                    hintKey: 'settings_v2_hint_labs',
                    assistantScoped: false
                  }, true)
                }
                .width('100%')
                .clip(true)
                .backgroundColor(Colors.card(this.elevated))
                .borderRadius(PhoneStyle.cardRadius)
                .border({
                  width: PhoneStyle.surfaceEdgeWidth(0.5),
                  color: PhoneStyle.cardBorder(this.env.dark),
                  radius: PhoneStyle.cardRadius
                })
                .shadow(PhoneStyle.cardElevation(this.env.dark))
              }
              .id('settings_v2.phone_chats.labs_direct')
            }
            ListItem() {
              Column() {
                PersonaSectionLabel({ text: tr('agent_console_common_settings') })
                Column() {
                  ForEach(this.shortSettingsProjection.commonCategories, (cat: SettingsV2CategoryMeta, ix: number) => {
                    this.categoryRow(cat, ix === this.shortSettingsProjection.commonCategories.length - 1)
                  }, (cat: SettingsV2CategoryMeta) => 'short_common:' + cat.id + ':' +
                    String(this.shortSettingsProjection.commonCategories.length) + ':' +
                    String(this.modifiedCategories.has(cat.id)) + ':' +
                    (cat.isHubRow ? this.hubBadge().label : ''))
                }
                .width('100%')
                .clip(true)
                .backgroundColor(Colors.card(this.elevated))
                .borderRadius(PhoneStyle.cardRadius)
                .border({
                  width: PhoneStyle.surfaceEdgeWidth(0.5),
                  color: PhoneStyle.cardBorder(this.env.dark),
                  radius: PhoneStyle.cardRadius
                })
                .shadow(PhoneStyle.cardElevation(this.env.dark))
              }
              .width('100%')
            }
            .id('settings_v2.short.common')

            if (this.shortSettingsProjection.moreCategories.length > 0) {
              ListItem() {
                Column({ space: Tokens.spaceS }) {
                  ShortSettingsMoreToggleRow({
                    expanded: this.moreSettingsExpanded,
                    elevated: this.elevated,
                    count: this.shortSettingsProjection.moreCategories.length,
                    onToggle: () => { this.moreSettingsExpanded = !this.moreSettingsExpanded; }
                  })
                  if (this.moreSettingsExpanded) {
                    Column() {
                      ForEach(this.shortSettingsProjection.moreCategories, (cat: SettingsV2CategoryMeta, ix: number) => {
                        this.categoryRow(cat, ix === this.shortSettingsProjection.moreCategories.length - 1)
                      }, (cat: SettingsV2CategoryMeta) => 'short_more:' + cat.id + ':' +
                        String(this.shortSettingsProjection.moreCategories.length) + ':' +
                        String(this.modifiedCategories.has(cat.id)) + ':' +
                        (cat.isHubRow ? this.hubBadge().label : ''))
                    }
                    .width('100%')
                    .clip(true)
                    .backgroundColor(Colors.card(this.elevated))
                    .borderRadius(PhoneStyle.cardRadius)
                    .border({
                      width: PhoneStyle.surfaceEdgeWidth(0.5),
                      color: PhoneStyle.cardBorder(this.env.dark),
                      radius: PhoneStyle.cardRadius
                    })
                    .shadow(PhoneStyle.cardElevation(this.env.dark))
                  }
                }
                .width('100%')
              }
              .id('settings_v2.short.more')
            }
          } else {
            ForEach(this.sections, (section: SettingsV2GroupSection) => {
              ListItem() {
                Column() {
                  if (section.group.assistantScoped && section.group.id === this.firstScopedGroupId()) {
                    SettingsV2ScopeBanner({
                      model: this.model,
                      elevated: this.elevated,
                      showSwitcher: true
                    })
                  }
                  PersonaSectionLabel({ text: tr(section.group.titleKey) })
                  Column() {
                    ForEach(section.categories, (cat: SettingsV2CategoryMeta, ix: number) => {
                      this.categoryRow(cat, ix === section.categories.length - 1)
                    }, (cat: SettingsV2CategoryMeta) => section.group.id + ':' + cat.id + ':' +
                      String(section.categories.length) + ':' +
                      String(this.modifiedCategories.has(cat.id)) + ':' +
                      (cat.isHubRow ? this.hubBadge().label : ''))
                  }
                  .width('100%')
                  .clip(true)
                  .backgroundColor(Colors.card(this.elevated))
                  .borderRadius(PhoneStyle.cardRadius)
                  .border({
                    width: PhoneStyle.surfaceEdgeWidth(0.5),
                    color: PhoneStyle.cardBorder(this.env.dark),
                    radius: PhoneStyle.cardRadius
                  })
                  .shadow(PhoneStyle.cardElevation(this.env.dark))
                }
                .width('100%')
              }
              .id('settings_v2.group.' + section.group.id)
            }, (section: SettingsV2GroupSection) => section.group.id + ':' +
              section.categories.map((c: SettingsV2CategoryMeta) => c.id).join(',') + ':' +
              (section.group.id === this.firstScopedGroupId() ? 'sw' : 'ns') + ':' +
              String(this.modifiedCategories.size) + ':' +
              this.hubBadge().label)
          }
        }
      }
      .cachedCount(5)
      .scrollBar(BarState.Off)
      .contentEndOffset(36)
      .width('100%')
      .height('100%')
      .padding({
        left: PhoneStyle.page,
        right: PhoneStyle.page,
        top: this.showDismissSearch && this.query.trim().length > 0 ? Tokens.spaceM : 0,
        bottom: Tokens.spaceM
      })
      .backgroundColor(Colors.listGroup(this.elevated))
      .id('settings_v2.home')

      Column().width(0).height(0).bindSheet($$this.checklistOpen, this.onboardingChecklistSheetBuilder(), {
        height: SheetSize.LARGE,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground
      })
      Column().width(0).height(0).bindSheet($$this.savedPromptsOpen, this.savedPromptsSheetBuilder(), {
        height: SheetSize.LARGE,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground
      })
    }
    .width('100%')
    .height('100%')
  }
}

/**
 * Convenience container rendering `SettingsV2CategoryView` when `category` is specified or
 * `SettingsV2Home` at the root.
 */
@ComponentV2
export struct SettingsV2View {
  @Require @Param model: ClientModel;
  @Param elevated: boolean = false;
  @Param category: SettingsV2CategoryId | undefined = undefined;
  @Param initialQuery: string = '';
  @Param showDismissSearch: boolean = false;
  @Param label: (page: string) => string = resolveSettingsLabelKey;
  @Event onOpen: (page: string) => void = () => {};
  @Event onStartFirstChat: () => void = () => {};
  @Event onPair: () => void = () => {};
  @Event onDemo: () => void = () => {};
  @Event onExitDemo: () => void = () => {};
  @Event onQueryChange: (query: string) => void = () => {};
  @Event onDismissSearch: () => void = () => {};

  build() {
    if (this.category) {
      SettingsV2CategoryView({
        model: this.model,
        category: this.category,
        elevated: this.elevated,
        label: this.label,
        onOpen: (page: string) => this.onOpen(page),
        onStartFirstChat: () => this.onStartFirstChat()
      })
    } else {
      SettingsV2Home({
        model: this.model,
        elevated: this.elevated,
        initialQuery: this.initialQuery,
        showDismissSearch: this.showDismissSearch,
        label: this.label,
        onOpen: (page: string) => this.onOpen(page),
        onPair: () => this.onPair(),
        onDemo: () => this.onDemo(),
        onExitDemo: () => this.onExitDemo(),
        onQueryChange: (q: string) => this.onQueryChange(q),
        onDismissSearch: () => this.onDismissSearch(),
        onStartFirstChat: () => this.onStartFirstChat()
      })
    }
  }
}
