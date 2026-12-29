/**
 * Global shell overlay stack extracted from Index.ets (#23046).
 *
 * Preserves exact Z-order layering (90 > 85 > 50 > 40 > 30 > 20), theme wrapping,
 * transparent pass-through hit testing, and all child UI identifiers.
 */

import { UIObserver, window } from '@kit.ArkUI';
import { ActiveRecordingsStore, activeRecordingsStore } from '../models/ActiveRecordingsStore';
import { KnowledgeRecording } from '../models/KnowledgeRecording';
import { ClientModel } from '../models/ClientModel';
import { DeviceFeatures } from '../models/DeviceFeatures';
import { DeviceLook } from '../models/DeviceLook';
import { UrgentCallCenter } from '../models/UrgentCallCenter';
import { ResourceRow } from '../models/Wire';
import { nativeLookTheme } from '../design/LookTheme';
import { Colors } from '../design/Colors';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment } from '../platform/NativeEnvironment';
import { NativeClipboardOfferWatcher } from '../platform/NativeClipboardOffer';
import { ClipboardOfferBanner } from './ClipboardOfferBanner';
import { FloatingToastOverlay } from './FloatingToastOverlay';
import { ComputerScreenPipOverlay } from './ComputerScreenPipOverlay';
import { PhoneMessageLiftHost, PhoneMessageLiftHostLayer } from './PhoneMessageLift';
import { CallReturnPill } from './CallReturnPill';
import { isCallReturnPillVisible } from '../core/ShellBannerLayout';
import { FoldOverlayFrame } from '../core/FoldPostureStress';
import type { FoldOverlayClearance } from '../core/FoldPostureStress';
import { ShellBannerMetrics, shellBannerMetrics } from '../models/ShellBannerMetrics';
import { ShortcutCheatSheetHud } from './ShortcutCheatSheetHud';
import { UrgentCallScreen } from './UrgentCallScreen';
import { PhoneChatsController } from '../models/PhoneChatsController';
import type { PhoneBarCard } from '../core/PhoneChats';
import { ConversationGroupActions } from '../models/AllChatActions';
import { SidebarTaskHistory } from '../models/AssistantRecentChats';
import type { AgentConsoleTab } from '../core/NativeTemplates';

@ComponentV2
export struct ShellOverlayHost {
  @Require @Param model: ClientModel;
  @Require @Param look: DeviceLook;
  @Require @Param environment: NativeEnvironment;
  @Require @Param clipboardOffer: NativeClipboardOfferWatcher;
  @Require @Param messageLift: PhoneMessageLiftHost;
  @Require @Param deviceState: DeviceFeatures;
  @Require @Param urgentCalls: UrgentCallCenter;
  @Param isWide: boolean = false;
  @Param supportsInspector: boolean = false;
  @Param compactNavInset: number = 0;
  @Param toastBottomOffset: number = 90;
  @Param viewingActiveVoiceChat: boolean = false;
  @Param shortcutHudOpen: boolean = false;
  @Param hideHubCompatBanner: boolean = false;
  @Param consoleMainBadge: number = 0;
  @Param consoleAgentsBadge: number = 0;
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
  @Event onClipboardSend: () => void = () => {};
  @Event onClipboardInsert: () => void = () => {};
  @Event onRestorePip: (row: ResourceRow) => void = () => {};
  @Event onReturnVoice: () => void = () => {};
  @Event onReturnWeeklyReview: (reviewId: string, callId: string) => void = () => {};
  @Event onCloseShortcutHud: () => void = () => {};
  @Event onOpenHubUpdate: () => void = () => {};
  @Local private bannerMetrics: ShellBannerMetrics = shellBannerMetrics;

  @Local private recordings: ActiveRecordingsStore = activeRecordingsStore;
  private recordingObserver: UIObserver | undefined = undefined;
  private recordingMounted: boolean = false;
  @Local private windowTopPx: number = 0;
  private hostWindow: window.Window | undefined = undefined;
  private rectChanged: (change: window.RectChangeOptions) => void = (change: window.RectChangeOptions): void => {
    if (this.hostWindow) this.windowTopPx = change.rect.top;
  };

  private isCallPillActive(): boolean {
    return isCallReturnPillVisible({
      hasProfile: !!this.model.profile.id,
      overlayVisible: this.urgentCalls.overlayVisible,
      voiceActive: this.deviceState.voiceActive,
      viewingActiveVoiceChat: this.viewingActiveVoiceChat,
      hasMinimizedCall: this.urgentCalls.hasMinimizedCall(),
      remoteLiveCallCount: this.urgentCalls.remoteLiveCalls().length,
      starterCallPhase: this.deviceState.starterCallPhase
    });
  }

  @Computed private get hasOtherRecording(): boolean {
    return !!this.model.profile.id && this.recordings.otherThan(KnowledgeRecording.activeCaptureId()).length > 0;
  }

  // Index owns phoneTop privately. Its banner is mounted only off the recordings
  // route. Observe that exact gate, including route-only changes in this window.
  private readRecordingBanner: () => void = (): void => {
    if (!this.recordingObserver) return;
    try {
      const mounted = this.getUIContext().getFrameNodeById('shell.active_recording.banner')?.isAttached() === true;
      if (mounted !== this.recordingMounted) {
        this.recordingMounted = mounted;
        this.syncBannerOverlay();
      }
    } catch (_) {
      // The window can detach before the last layout callback.
    }
  };

  private stopRecordingObserver(): void {
    try { this.recordingObserver?.off('didLayout', this.readRecordingBanner); } catch (_) {}
    this.recordingObserver = undefined;
    this.recordingMounted = false;
  }

  @Monitor(
    'model.profile',
    'model.demo',
    'urgentCalls.overlayVisible',
    'urgentCalls.minimized',
    'urgentCalls.activeCall',
    'urgentCalls.liveCalls',
    'deviceState.voiceActive',
    'deviceState.starterCallPhase',
    'viewingActiveVoiceChat',
    'isWide',
    'compactNavInset',
    'hasOtherRecording', 'windowTopPx', 'environment.keyboardHeightPx',
    'environment.foldStatus', 'environment.foldDisplayMode',
    'environment.windowWidthVp', 'environment.windowHeightPx', 'environment.fontScale',
    'environment.creaseTopPx', 'environment.creaseHeightPx', 'environment.nativeHoverAvailable'
  )
  private syncBannerOverlay(): void {
    const frame = new FoldOverlayFrame();
    try {
      const ui = this.getUIContext();
      if (this.hasOtherRecording && !this.recordingObserver) {
        const observer = ui.getUIObserver();
        observer.on('didLayout', this.readRecordingBanner);
        this.recordingObserver = observer;
        this.recordingMounted = ui.getFrameNodeById('shell.active_recording.banner')?.isAttached() === true;
      } else if (!this.hasOtherRecording && this.recordingObserver) {
        this.stopRecordingObserver();
      }
      frame.widthVp = this.environment.windowWidthVp;
      frame.windowTopVp = ui.px2vp(this.windowTopPx);
      frame.keyboardHeightVp = ui.px2vp(this.environment.keyboardHeightPx);
      frame.recordingVisible = this.hasOtherRecording && this.recordingMounted;
      frame.heightVp = ui.px2vp(this.environment.windowHeightPx);
      frame.foldStatus = this.environment.foldStatus;
      frame.foldDisplayMode = this.environment.foldDisplayMode;
      frame.fontScale = this.environment.fontScale;
      if (this.environment.nativeHoverAvailable) {
        frame.creaseTopVp = ui.px2vp(this.environment.creaseTopPx);
        frame.creaseHeightVp = ui.px2vp(this.environment.creaseHeightPx);
      }
    } catch (_) {
      // Keep the last valid frame until this host has a UI context again.
      return;
    }
    const voice = this.deviceState.voiceActive && !this.viewingActiveVoiceChat;
    const starter = !this.deviceState.voiceActive && ['opening', 'still_opening', 'binding'].includes(this.deviceState.starterCallPhase);
    const other = this.urgentCalls.hasMinimizedCall() || (!this.deviceState.voiceActive && this.urgentCalls.remoteLiveCalls().length > 0);
    frame.callRows = (voice || starter) && other ? 2 : 1;
    this.bannerMetrics.syncFoldFrame(frame);
    this.bannerMetrics.syncCallOverlay(
      this.isCallPillActive(),
      this.isWide,
      this.model.demo && !!this.model.profile.id,
      this.compactNavInset
    );
  }

  @Computed private get callClearance(): FoldOverlayClearance {
    return this.bannerMetrics.clearance(Tokens.spaceXs);
  }

  private computeCallReturnPillTopPadding(): Padding {
    const layout = this.callClearance;
    const below = layout.creaseBottomVp > layout.creaseTopVp && layout.callTopVp >= layout.creaseBottomVp &&
      layout.inspectorHeightVp <= layout.callTopVp;
    return { left: Tokens.page, right: Tokens.page + (below ? 0 : layout.inspectorWidthVp), top: layout.callTopVp };
  }

  aboutToAppear(): void {
    try {
      const name = this.getUIContext().getWindowName();
      if (name) {
        this.hostWindow = window.findWindow(name);
        this.windowTopPx = this.hostWindow.getWindowProperties().windowRect.top;
        this.hostWindow.on('windowRectChange', this.rectChanged);
      }
    } catch (_) {
      // Full-screen hosts may not expose a named window during startup.
      this.hostWindow = undefined;
    }
    this.syncBannerOverlay();
  }

  aboutToDisappear(): void {
    this.stopRecordingObserver();
    try { this.hostWindow?.off('windowRectChange', this.rectChanged); } catch (_) {}
    this.hostWindow = undefined;
    // Leave inspector ownership to FoldInspectorPanel's owner-checked releaseInspector().
    this.bannerMetrics.resetOverlay();
  }

  private showAppTooOldGuidance(): void {
    const detail = this.model.hubCompatDetail || tr('hub_compat_app_too_old');
    const message = detail + '\n\n' + tr('hub_compat_guidance_dialog_body');
    this.getUIContext().showAlertDialog({
      title: tr('hub_compat_guidance_dialog_title'),
      message: message,
      primaryButton: { value: tr('hub_compat_recheck'), action: () => { void this.model.recheckHubCompatibility(); } },
      secondaryButton: { value: tr('confirm'), action: () => {} }
    });
  }

  private recover(): void {
    Haptics.tap();
    this.showAppTooOldGuidance();
  }

  private retry(): void {
    Haptics.tap();
    void this.model.recheckHubCompatibility();
  }

  private openSettings(): void {
    Haptics.tap();
    this.onOpenHubUpdate();
  }

  private dismiss(): void {
    Haptics.tap();
    this.model.dismissHubCompatNotice();
  }

  @Builder private hubCompatMessage(appTooOld: boolean) {
    Text(this.model.hubCompatDetail || tr(appTooOld ? 'hub_compat_app_too_old' : 'hub_compat_hub_too_old'))
      .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('secondary'))
      .maxFontScale(Tokens.typeMaxScale('secondary'))
      .fontColor(Colors.ink)
      .width('100%')
      .id('shell.hub_compat.message')
  }

  @Builder private hubCompatRecheckButton() {
    Button(tr('hub_compat_recheck'), { buttonStyle: ButtonStyleMode.TEXTUAL })
      .constraintSize({ minHeight: Tokens.controlBar })
      .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('label'))
      .maxFontScale(Tokens.typeMaxScale('label'))
      .fontColor(Colors.link)
      .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
      .onClick(() => this.retry())
      .id('shell.hub_compat.recheck')
  }

  @Builder private hubCompatBanner() {
    Column() {
    if (this.model.hubCompat === 'appTooOld') {
      Column({ space: Tokens.spaceXs }) {
        Row({ space: Tokens.spaceS }) {
          SymbolGlyph($r('sys.symbol.exclamationmark_triangle_fill'))
            .fontSize('15vp')
            .fontColor([Colors.danger])
            .accessibilityLevel('no')
          Text(tr('hub_compat_app_too_old_title'))
            .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.danger)
            .layoutWeight(1)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .id('shell.hub_compat.title')
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)
        this.hubCompatMessage(true)
        Text(tr('hub_compat_app_too_old_guidance'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
          .id('shell.hub_compat.guidance')
        Row({ space: Tokens.spaceM }) {
          Button(tr('hub_compat_open_guidance'), { buttonStyle: ButtonStyleMode.TEXTUAL })
            .constraintSize({ minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.link)
            .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
            .onClick(() => this.recover())
            .id('shell.hub_compat.guide')
          this.hubCompatRecheckButton()
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceXs })
      .backgroundColor(Colors.dangerWash)
      .borderRadius(Tokens.radiusCard)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.danger, radius: Tokens.radiusCard })
      .shadow(PhoneStyle.floatingElevation(this.environment.dark))
    } else {
      Column({ space: Tokens.spaceXxs }) {
        Row({ space: Tokens.spaceS }) {
          SymbolGlyph($r('sys.symbol.exclamationmark_triangle_fill'))
            .fontSize('15vp')
            .fontColor([Colors.working])
            .accessibilityLevel('no')
          Row() {
            this.hubCompatMessage(false)
          }.layoutWeight(1)
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)
        Row({ space: Tokens.spaceM }) {
          Button(tr('hub_compat_update_hub'), { buttonStyle: ButtonStyleMode.TEXTUAL })
            .constraintSize({ minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.link)
            .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
            .onClick(() => this.openSettings())
            .id('shell.hub_compat.update')
          this.hubCompatRecheckButton()
          Button(tr('hub_compat_dismiss'), { buttonStyle: ButtonStyleMode.TEXTUAL })
            .constraintSize({ minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.secondary)
            .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
            .onClick(() => this.dismiss())
            .id('shell.hub_compat.dismiss')
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXxs })
      .backgroundColor(Colors.workingWash)
      .borderRadius(Tokens.radiusCard)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.working, radius: Tokens.radiusCard })
      .shadow(PhoneStyle.floatingElevation(this.environment.dark))
    }
    }.width('100%').id('shell.hub_compat.banner')
  }

  build() {
    Stack({ alignContent: Alignment.TopStart }) {
      Column() {
        if (this.clipboardOffer.activeOffer && !this.clipboardOffer.inlineComposerFocused) {
          Column() {
            ClipboardOfferBanner({
              offer: this.clipboardOffer.activeOffer!,
              busy: this.clipboardOffer.busy,
              onSendToMachine: () => this.onClipboardSend(),
              onInsertToChat: () => this.onClipboardInsert(),
              onDismiss: () => { this.clipboardOffer.dismiss(); }
            })
          }
          .width('100%')
          .padding({ left: 16, right: 16, top: this.isWide ? 12 : Math.max(54, this.compactNavInset + 50), bottom: 6 })
          .alignItems(HorizontalAlign.Center)
          .hitTestBehavior(HitTestMode.Transparent)
        }
        FloatingToastOverlay({
          reconnecting: !!this.model.profile.id && !this.model.demo && !this.model.connected && this.model.hubCompat === 'ok',
          topOffset: this.isWide ? 14 : Math.max(58, this.compactNavInset + 56),
          dockedBottom: !this.isWide,
          bottomOffset: this.toastBottomOffset,
          consoleActive: !!this.model.profile.id && !this.hideHubCompatBanner,
          consoleSection: this.model.section,
          consoleMainBadge: this.consoleMainBadge,
          consoleAgentsBadge: this.consoleAgentsBadge,
          onSelectConsoleTab: (tab: AgentConsoleTab) => this.onSelectConsoleTab(tab),
          phoneChatsModel: this.model,
          phoneChatsLook: this.look,
          phoneChatsController: this.phoneChatsController,
          phoneChatsTaskHistory: this.phoneChatsTaskHistory,
          phoneChatsGroupActions: this.phoneChatsGroupActions,
          phoneChatsActive: this.phoneChatsActive,
          phoneChatsShowBar: this.phoneChatsShowBar,
          phoneChatsShowHistory: this.phoneChatsShowHistory,
          phoneChatsHistoryProgress: this.phoneChatsHistoryProgress,
          phoneChatsActiveChoiceId: this.phoneChatsActiveChoiceId,
          phoneChatsSelectedKey: this.phoneChatsSelectedKey,
          phoneChatsBottomRoomVp: this.phoneChatsBottomRoomVp,
          phoneChatsCompactInset: this.compactNavInset,
          onPhoneChatsSelectTab: (card: PhoneBarCard) => this.onPhoneChatsSelectTab(card),
          onPhoneChatsBeginDragFromBar: (card: PhoneBarCard) => this.onPhoneChatsBeginDragFromBar(card),
          onPhoneChatsUnpinQuick: (card: PhoneBarCard) => this.onPhoneChatsUnpinQuick(card),
          onPhoneChatsOpenHistory: () => this.onPhoneChatsOpenHistory(),
          onPhoneChatsCloseHistory: () => this.onPhoneChatsCloseHistory(),
          onPhoneChatsOpenChat: (row: ResourceRow) => this.onPhoneChatsOpenChat(row),
          onPhoneChatsOpenMain: () => this.onPhoneChatsOpenMain(),
          onPhoneChatsNewChat: () => this.onPhoneChatsNewChat(),
          onPhoneChatsOpenSettings: () => this.onPhoneChatsOpenSettings(),
          onPhoneChatsOpenAllChats: () => this.onPhoneChatsOpenAllChats(),
          onPhoneChatsConfirmEdit: () => this.onPhoneChatsConfirmEdit()
        })
      }
      .width('100%')
      .height('100%')
      .alignItems(HorizontalAlign.Center)
      .justifyContent(this.isWide ? FlexAlign.Start : FlexAlign.End)
      .hitTestBehavior(HitTestMode.Transparent)
      .zIndex(20)

      Stack() {
        ComputerScreenPipOverlay({
          topOffset: this.isWide ? 20 : Math.max(58, this.compactNavInset + 56),
          bottomOffset: this.toastBottomOffset + 16,
          onRestore: (row: ResourceRow): void => {
            this.onRestorePip(row);
          }
        })
      }
      .width('100%')
      .height('100%')
      .hitTestBehavior(HitTestMode.Transparent)
      .zIndex(30)

      if (this.messageLift.current) {
        Column() {
          WithTheme({
            theme: nativeLookTheme(this.look, this.model.style, this.environment.dark),
            colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT
          }) {
            PhoneMessageLiftHostLayer({ content: this.messageLift.current!.content })
          }
        }
        .width('100%')
        .height('100%')
        .zIndex(40)
      }

      if (this.isCallPillActive()) {
        Column() {
          Scroll() {
            CallReturnPill({
              showVoicePill: this.deviceState.voiceActive && !this.viewingActiveVoiceChat,
              onReturnVoice: () => this.onReturnVoice(),
              onReturnUrgent: () => {
                if (this.urgentCalls.activeReviewId) {
                  this.onReturnWeeklyReview(this.urgentCalls.activeReviewId, this.urgentCalls.activeReviewCallId);
                } else {
                  this.urgentCalls.restore();
                }
              },
              onEndRemoteLiveCall: (callId: string) => {
                this.urgentCalls.endLiveCall(this.model, callId).catch(() => {});
              }
            })
          }
          .constraintSize({ maxHeight: this.environment.windowHeightPx > 0 ? this.callClearance.callHeightVp : '100%' })
          .scrollBar(BarState.Off)
          .clip(true)
        }
        .width('100%')
        .padding(this.computeCallReturnPillTopPadding())
        .alignItems(HorizontalAlign.Center)
        .position({ x: 0, y: 0 })
        .hitTestBehavior(HitTestMode.Transparent)
        .zIndex(50)
      }

      if (this.model.showHubCompatBanner() && !this.hideHubCompatBanner) {
        Column() {
          this.hubCompatBanner()
        }
        .width('100%')
        .padding({ left: Tokens.page, right: Tokens.page, top: this.isWide ? (this.model.demo ? 46 : 12) : Math.max(54, this.compactNavInset + 50) })
        .alignItems(HorizontalAlign.Center)
        .position({ x: 0, y: 0 })
        .hitTestBehavior(HitTestMode.Transparent)
        .zIndex(60)
      }

      if (this.shortcutHudOpen) {
        Column() {
          WithTheme({
            theme: nativeLookTheme(this.look, this.model.style, this.environment.dark),
            colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT
          }) {
            ShortcutCheatSheetHud({
              supportsInspector: this.isWide && this.supportsInspector,
              isWide: this.isWide,
              onClose: () => this.onCloseShortcutHud()
            })
          }
        }
        .width('100%')
        .height('100%')
        .zIndex(85)
      }

      if (this.urgentCalls.overlayVisible) {
        Column() {
          WithTheme({
            theme: nativeLookTheme(this.look, this.model.style, this.environment.dark),
            colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT
          }) {
            UrgentCallScreen()
          }
        }
        .width('100%')
        .height('100%')
        .zIndex(90)
      }
    }
    .width('100%')
    .height('100%')
    .hitTestBehavior(HitTestMode.Transparent)
  }
}
