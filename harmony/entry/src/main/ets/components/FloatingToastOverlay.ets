import { Colors } from '../design/Colors';
import { Motion } from '../design/Motion';
import { PhoneStyle } from '../design/PhoneStyle';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import { ToastCenter, toastCenter } from '../models/ToastCenter';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { Haptics } from '../platform/Haptics';
import { WorkingArcSpinner } from './StatusMotionMarks';
import { AgentConsoleTabBar } from './PhoneAgentSettingsPage';
import { PhoneChatsTrialHost } from './settings/PhoneFirstTrialViews';
import { ClientModel } from '../models/ClientModel';
import { DeviceLook } from '../models/DeviceLook';
import { PhoneChatsController } from '../models/PhoneChatsController';
import { ConversationGroupActions } from '../models/AllChatActions';
import { SidebarTaskHistory } from '../models/AssistantRecentChats';
import { ResourceRow } from '../models/Wire';
import type { PhoneBarCard } from '../core/PhoneChats';
import { resolveAgentConsoleTab, type AgentConsoleTab } from '../core/NativeTemplates';
import { nativeTemplateStore, NativeTemplateStore } from '../platform/NativeTemplateStore';

/**
 * Floating frosted-glass toast & connection status overlay matching iOS `Toasts.swift` / `Notice.swift`.
 * Never shifts underlying layout and lets touches pass through everywhere outside the capsule.
 */
@ComponentV2
export struct FloatingToastOverlay {
  @Param reconnecting: boolean = false;
  @Param topOffset: number = 12;
  @Param dockedBottom: boolean = false;
  @Param bottomOffset: number = 16;
  @Param consoleActive: boolean = false;
  @Param consoleSection: number = 0;
  @Param consoleMainBadge: number = 0;
  @Param consoleAgentsBadge: number = 0;
  @Param phoneChatsModel: ClientModel | undefined = undefined;
  @Param phoneChatsLook: DeviceLook | undefined = undefined;
  @Param phoneChatsController: PhoneChatsController | undefined = undefined;
  @Param phoneChatsTaskHistory: SidebarTaskHistory | undefined = undefined;
  @Param phoneChatsGroupActions: ConversationGroupActions | undefined = undefined;
  @Param phoneChatsActive: boolean = false;
  @Param phoneChatsShowBar: boolean = false;
  @Param phoneChatsShowHistory: boolean = false;
  @Param phoneChatsHistoryProgress: number = 0;
  @Param phoneChatsActiveChoiceId: string = 'assistant';
  @Param phoneChatsSelectedKey: string = '';
  @Param phoneChatsBottomRoomVp: number = 0;
  @Param phoneChatsCompactInset: number = 0;
  @Event onSelectConsoleTab: (tab: AgentConsoleTab) => void = () => {};
  @Event onPhoneChatsSelectTab: (card: PhoneBarCard) => void = () => {};
  @Event onPhoneChatsBeginDragFromBar: (card: PhoneBarCard) => void = () => {};
  @Event onPhoneChatsUnpinQuick: (card: PhoneBarCard) => void = () => {};
  @Event onPhoneChatsOpenHistory: () => void = () => {};
  @Event onPhoneChatsCloseHistory: () => void = () => {};
  @Event onPhoneChatsOpenChat: (row: ResourceRow) => void = () => {};
  @Event onPhoneChatsOpenMain: () => void = () => {};
  @Event onPhoneChatsNewChat: () => void = () => {};
  @Event onPhoneChatsOpenSettings: () => void = () => {};
  @Event onPhoneChatsOpenAllChats: () => void = () => {};
  @Event onPhoneChatsConfirmEdit: () => void = () => {};
  @Local private toasts: ToastCenter = toastCenter;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private templateStore: NativeTemplateStore = nativeTemplateStore;

  private iconFor(kind: string): Resource {
    if (kind === 'error') return $r('sys.symbol.exclamationmark_triangle');
    if (kind === 'success') return $r('sys.symbol.checkmark_circle');
    return $r('sys.symbol.info_circle');
  }

  private tintFor(kind: string): ResourceColor {
    if (kind === 'error') return Colors.danger;
    if (kind === 'success') return Colors.positive;
    return Colors.link;
  }

  private iconWellFor(kind: string): ResourceColor {
    if (kind === 'error') return Colors.dangerWash;
    if (kind === 'success') return Colors.unreadWash;
    return Colors.needsWash;
  }

  build() {
    Stack({ alignContent: this.dockedBottom ? Alignment.Bottom : Alignment.Top }) {
      if (this.phoneChatsActive && this.phoneChatsModel && this.phoneChatsLook && this.phoneChatsController && this.phoneChatsTaskHistory) {
        PhoneChatsTrialHost({
          model: this.phoneChatsModel,
          look: this.phoneChatsLook,
          controller: this.phoneChatsController,
          taskHistory: this.phoneChatsTaskHistory,
          groupActions: this.phoneChatsGroupActions,
          activeChoiceId: this.phoneChatsActiveChoiceId,
          selectedConversationKey: this.phoneChatsSelectedKey,
          showBar: this.phoneChatsShowBar,
          showHistory: this.phoneChatsShowHistory,
          historyProgress: this.phoneChatsHistoryProgress,
          bottomBarRoomVp: this.phoneChatsBottomRoomVp,
          compactNavInset: this.phoneChatsCompactInset,
          onSelectTab: (card: PhoneBarCard) => this.onPhoneChatsSelectTab(card),
          onBeginDragFromBar: (card: PhoneBarCard) => this.onPhoneChatsBeginDragFromBar(card),
          onUnpinQuick: (card: PhoneBarCard) => this.onPhoneChatsUnpinQuick(card),
          onOpenHistory: () => this.onPhoneChatsOpenHistory(),
          onCloseHistory: () => this.onPhoneChatsCloseHistory(),
          onOpenChat: (row: ResourceRow) => this.onPhoneChatsOpenChat(row),
          onOpenMain: () => this.onPhoneChatsOpenMain(),
          onNewChat: () => this.onPhoneChatsNewChat(),
          onOpenSettings: () => this.onPhoneChatsOpenSettings(),
          onOpenAllChats: () => this.onPhoneChatsOpenAllChats(),
          onConfirmEdit: () => this.onPhoneChatsConfirmEdit()
        })
      }
    Column({ space: Tokens.spaceS }) {
      if (this.toasts.current) {
        Row({ space: 10 }) {
          Stack() {
            SymbolGlyph(this.iconFor(this.toasts.current.kind))
              .fontSize(Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab))
              .fontColor([this.tintFor(this.toasts.current.kind)])
          }
          .width(28)
          .height(28)
          .borderRadius(Tokens.radiusCard)
          .backgroundColor(this.iconWellFor(this.toasts.current.kind))
          Text(this.toasts.current.message)
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontFeature(Tokens.tabularNumerals)
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(3)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .flexShrink(1)
          if (this.toasts.current.actionTitle && this.toasts.current.onAction) {
            Button(this.toasts.current.actionTitle, { type: ButtonType.Capsule })
              .constraintSize({ minHeight: 30 })
              .padding({ left: 11, right: 11, top: 5, bottom: 5 })
              .responseRegion({ x: 0, y: -7, width: '100%', height: Tokens.controlBar })
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
              .fontWeight(FontWeight.Bold)
              .fontColor(Colors.link)
              .backgroundColor(Colors.selection)
              .onClick(() => {
                Haptics.tap();
                const cb = this.toasts.current?.onAction;
                this.toasts.dismiss();
                if (cb) cb();
              })
              .id('toast.action')
          }
        }
        .padding({ left: Tokens.spaceM, right: Tokens.spaceL, top: Tokens.spaceS, bottom: Tokens.spaceS })
        .constraintSize({ maxWidth: 420 })
        .backgroundColor(Colors.toastSurface)
        .backgroundBlurStyle(BlurStyle.COMPONENT_THICK)
        .borderRadius(Tokens.radiusCapsule)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.75), color: PhoneStyle.floatingBorder(this.env.dark), radius: Tokens.radiusCapsule })
        .shadow(PhoneStyle.heroElevation(this.env.dark))
        .onClick(() => this.toasts.dismiss())
        .transition(Motion.slideFade(this.env.reduceMotion, this.dockedBottom ? 16 : -16))
        .id('floating.toast')
      } else if (this.reconnecting) {
        Row({ space: Tokens.spaceS }) {
          WorkingArcSpinner({ diameter: 14, tint: Colors.working, surface: Color.Transparent, showCoreDot: false })
          Text(tr('work_live_reconnecting'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .padding({ left: 14, right: 14, top: Tokens.spaceS, bottom: Tokens.spaceS })
        .backgroundColor(Colors.toastSurface)
        .backgroundBlurStyle(BlurStyle.COMPONENT_THICK)
        .borderRadius(Tokens.radiusCapsule)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.75), color: PhoneStyle.floatingBorder(this.env.dark), radius: Tokens.radiusCapsule })
        .shadow(PhoneStyle.heroElevation(this.env.dark))
        .hitTestBehavior(HitTestMode.None)
        .transition(Motion.slideFade(this.env.reduceMotion, this.dockedBottom ? 14 : -14))
        .id('floating.connection')
      }
      if (this.consoleActive && this.templateStore.agentsConsole) {
        AgentConsoleTabBar({
          selected: resolveAgentConsoleTab(this.consoleSection),
          mainBadge: this.consoleMainBadge,
          agentsBadge: this.consoleAgentsBadge,
          onSelect: (tab: AgentConsoleTab) => this.onSelectConsoleTab(tab)
        })
      }
    }
    .width('100%')
    .padding(this.dockedBottom
      ? { left: 20, right: 20, bottom: this.bottomOffset }
      : { left: 20, right: 20, top: this.topOffset })
    .alignItems(HorizontalAlign.Center)
    .hitTestBehavior(HitTestMode.Transparent)
    }
    .width('100%')
    .height('100%')
    .hitTestBehavior(HitTestMode.Transparent)
  }
}
