import { Colors } from '../design/Colors';
import { PersonaSectionLabel } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { Symbols } from '../design/Symbols';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { TokenFormat } from '../core/TokenUsage';
import {
  FLEET_CRITICAL_PERCENT,
  FLEET_CPU_WARNING_PERCENT,
  FLEET_MEMORY_WARNING_PERCENT,
  fleetReadingLabel,
  parseResourcesSection,
  resourcesFleetStatus
} from '../core/ResourcesCore';
import type {
  QuotaResetKind,
  QuotaTileTone,
  ResourcesQuotaTileSummary,
  ResourcesSection
} from '../core/ResourcesCore';
import { ClientModel } from '../models/ClientModel';
import { ResourcesModel } from '../models/ResourcesModel';
import {
  SubscriptionAccount
} from '../models/MachineSubscriptionUsage';
import { ResourceRow, Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { MachineDirectory } from './MachineDirectory';
import { MachineSubscriptionCards, QuotaAccountLabel } from './MachineSubscriptionCards';
import { TokenUsageSheet } from './TokenUsageSheet';

@ComponentV2
export struct ResourcesPage {
  @Require @Param model: ClientModel;
  @Param resourcesModel?: ResourcesModel = undefined;
  @Param initialSection: string = 'usage';
  @Param active: boolean = true;
  @Event onMachineAction: (kind: string, row?: ResourceRow) => void = () => {};
  @Event onMachine: (row: ResourceRow) => void = () => {};
  @Event onDetails: (row: ResourceRow) => void = () => {};
  @Event onComputer: (row: ResourceRow) => void = () => {};
  @Event onComputerUnlock: (row: ResourceRow) => void = () => {};
  @Event onManage: () => void = () => {};
  @Event onSession: (row: ResourceRow) => void = () => {};
  @Event onStorageMap: (row: ResourceRow) => void = () => {};
  @Event onTerminals: (row: ResourceRow) => void = () => {};

  private dispatchMachineAction(kind: string, row?: ResourceRow): void {
    this.onMachineAction(kind, row);
    if (kind === 'machine' && row) this.onMachine(row);
    else if (kind === 'details' && row) this.onDetails(row);
    else if (kind === 'computer' && row) this.onComputer(row);
    else if (kind === 'computer_unlock' && row) this.onComputerUnlock(row);
    else if (kind === 'manage') this.onManage();
    else if (kind === 'session' && row) this.onSession(row);
    else if (kind === 'storage_map' && row) this.onStorageMap(row);
    else if (kind === 'terminals' && row) this.onTerminals(row);
  }

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private ownedResources: ResourcesModel = new ResourcesModel();
  @Local private activeSection: ResourcesSection = 'usage';
  @Local private paneWidth: number = 0;

  private get resources(): ResourcesModel { return this.resourcesModel ?? this.ownedResources; }
  @Computed get isCompact(): boolean { return this.env.isCompactSlab || Tokens.isCompactWidth(this.paneWidth); }

  aboutToAppear(): void {
    this.activeSection = parseResourcesSection(this.initialSection);
    this.resources.setSection(this.activeSection);
    this.onScopeOrConnectionChanged();
  }

  aboutToDisappear(): void {
    this.resources.suspend();
  }

  @Monitor('initialSection')
  onInitialSectionChanged(): void {
    this.activeSection = parseResourcesSection(this.initialSection);
    this.resources.setSection(this.activeSection);
  }

  @Monitor('model.connected', 'model.profile', 'model.demo', 'active', 'resourcesModel')
  onScopeOrConnectionChanged(): void {
    if (this.activeSection && this.resources.section !== this.activeSection) {
      this.resources.setSection(this.activeSection);
    }
    if (!this.active) {
      this.resources.suspend();
      return;
    }
    this.resources.quotaExpiry.setActive(true);
    this.syncSubscriptionsAndRefresh();
  }

  private syncSubscriptionsAndRefresh(): void {
    if (typeof this.resources.isWarmFor === 'function' && this.resources.isWarmFor(this.model) &&
      (!this.model.demo || this.resources.subscriptions.accounts.length > 0)) {
      return;
    }
    this.resources.refresh(this.model).catch(() => undefined);
    if (this.model.demo) {
      const now = Date.now();
      const iso = (ms: number): string => new Date(ms).toISOString();
      const wClaude5h: Record<string, Object> = Wire.payload(
        ['label', 'window_minutes', 'used_percent', 'resets_at', 'protect_percent'],
        ['5h', 300, 76, iso(now + 95 * 60_000), 95]
      );
      const wClaude7d: Record<string, Object> = Wire.payload(
        ['label', 'window_minutes', 'used_percent', 'resets_at'],
        ['7d', 10080, 41, iso(now + 52 * 3600_000)]
      );
      const wCodex5h: Record<string, Object> = Wire.payload(
        ['label', 'window_minutes', 'used_percent', 'resets_at'],
        ['5h', 300, 32, iso(now + 210 * 60_000)]
      );
      const claudeWindows: Object[] = [wClaude5h, wClaude7d];
      const codexWindows: Object[] = [wCodex5h];
      const claudeMachines: Object[] = ['Mac Studio'];
      const codexMachines: Object[] = ['Dev Linux'];
      this.resources.subscriptions.accounts = [
        new SubscriptionAccount(Wire.payload(
          ['id', 'provider', 'name', 'plan', 'sampled_at', 'stale_at', 'local', 'machines', 'windows'],
          ['demo-claude', 'anthropic', 'Claude Max', 'max', iso(now - 45_000), iso(now + 120_000), true, claudeMachines, claudeWindows]
        ), 'demo'),
        new SubscriptionAccount(Wire.payload(
          ['id', 'provider', 'name', 'plan', 'sampled_at', 'stale_at', 'local', 'machines', 'windows'],
          ['demo-codex', 'openai', 'Codex Pro', 'pro', iso(now - 30_000), iso(now + 120_000), true, codexMachines, codexWindows]
        ), 'demo')
      ];
    }
  }

  private sidePadding(): number {
    return this.isCompact ? Tokens.spaceM : Tokens.spaceL;
  }

  private paceText(): string {
    const ahead = this.resources.todaySummary.aheadPercent;
    if (ahead === null) return '';
    if (ahead > 5) return tr('resources_tile_pace_more').replace('{percent}', String(Math.abs(ahead)));
    if (ahead < -5) return tr('resources_tile_pace_less').replace('{percent}', String(Math.abs(ahead)));
    return tr('resources_tile_pace_same');
  }

  private paceColor(): ResourceColor {
    const ahead = this.resources.todaySummary.aheadPercent;
    if (ahead === null) return Colors.secondary;
    if (ahead > 5) return Colors.working;
    if (ahead < -5) return Colors.positive;
    return Colors.secondary;
  }

  private cpuMeterColor(pct: number): ResourceColor {
    if (pct >= FLEET_CRITICAL_PERCENT) return Colors.danger;
    if (pct >= FLEET_CPU_WARNING_PERCENT) return Colors.working;
    return Colors.positive;
  }

  private memoryMeterColor(pct: number): ResourceColor {
    if (pct >= FLEET_CRITICAL_PERCENT) return Colors.danger;
    if (pct >= FLEET_MEMORY_WARNING_PERCENT) return Colors.working;
    return Colors.link;
  }

  private quotaToneColor(tone: QuotaTileTone): ResourceColor {
    if (tone === 'danger') return Colors.danger;
    if (tone === 'caution') return Colors.working;
    return Colors.positive;
  }

  private quotaResetText(quota: ResourcesQuotaTileSummary | null): string {
    if (!quota) return '';
    const k: QuotaResetKind = quota.resetKind;
    if (k === 'soon') return tr('sub_usage_soon');
    if (k === 'mins') return tr('sub_usage_reset_mins').replace('{1}', String(quota.resetPrimaryArg));
    if (k === 'clock') return tr('sub_usage_reset_clock').replace('{1}', quota.resetClockText);
    if (k === 'hours') return tr('sub_usage_reset_hours').replace('{1}', String(quota.resetPrimaryArg));
    if (k === 'days') {
      return tr('sub_usage_reset_days')
        .replace('{1}', String(quota.resetPrimaryArg))
        .replace('{2}', String(quota.resetSecondaryArg));
    }
    return '';
  }

  private fleetStatusText(): string {
    return resourcesFleetStatus(this.resources.fleetSummary, tr);
  }

  private todayTokensText(): string {
    const today = this.resources.todaySummary;
    return today.source === 'none' ? tr('unknown') : TokenFormat.count(today.todayTokens);
  }

  private fleetStatusColor(): ResourceColor {
    const f = this.resources.fleetSummary;
    if (f.anyCritical) return Colors.danger;
    if (f.busyCount > 0 || f.offlineCount > 0) return Colors.working;
    return Colors.secondary;
  }

  private sectionLabel(sec: ResourcesSection): string {
    if (sec === 'usage') return tr('resources_tab_usage');
    if (sec === 'computers') return tr('resources_tab_computers');
    return tr('resources_tab_quotas');
  }

  private selectSection(sec: ResourcesSection): void {
    Haptics.selection();
    this.activeSection = sec;
    this.resources.setSection(sec);
    if (sec === 'quotas' && !this.model.demo && this.model.connected) {
      if (typeof this.resources.isWarmFor === 'function' && !this.resources.isWarmFor(this.model)) {
        this.resources.refresh(this.model).catch(() => undefined);
      } else {
        this.resources.refreshQuotas(this.model).catch(() => undefined);
      }
    }
  }

  @Builder miniProgressBar(percent: () => number, fillColor: () => ResourceColor) {
    Stack({ alignContent: Alignment.Start }) {
      Row().width('100%').height(4).borderRadius(2).backgroundColor(Colors.control)
      Row()
        .width(String(Math.round(Math.max(0, Math.min(100, percent())))) + '%')
        .height(4)
        .borderRadius(2)
        .backgroundColor(fillColor())
    }
    .width('100%')
    .height(4)
    .clip(true)
  }

  @Builder summaryTileToday() {
    Button({ type: ButtonType.Normal, stateEffect: false }) {
      Column({ space: Tokens.spaceXs }) {
        Text(tr('resources_tile_today_usage'))
          .fontSize(Tokens.typeSize('label', this.isCompact))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.secondary)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })

        Text(this.todayTokensText())
          .fontSize(Tokens.typeSize('metricCompact', this.isCompact))
          .minFontScale(Tokens.typeMinScale('metricCompact'))
          .maxFontScale(Tokens.typeMaxScale('metricCompact'))
          .fontWeight(FontWeight.Bold)
          .fontColor(Colors.ink)
          .fontFeature(Tokens.tabularNumerals)
          .maxLines(1)

        if (this.resources.todayCurve && this.resources.todayCurve.sparkline.length > 0) {
          Row({ space: 1 }) {
            ForEach(this.resources.todayCurve.sparkline, (frac: number, idx: number) => {
              Stack({ alignContent: Alignment.Bottom }) {
                if ((this.resources.todayCurve?.usualSparkline[idx] ?? 0) > 0) {
                  Row()
                    .width('100%')
                    .height(Math.max(2, Math.round((this.resources.todayCurve?.usualSparkline[idx] ?? 0) * 16)))
                    .backgroundColor(Colors.control)
                    .borderRadius(1)
                }
                Row()
                  .width('100%')
                  .height(Math.max(2, Math.round(frac * 16)))
                  .backgroundColor(Colors.link)
                  .borderRadius(1)
              }
              .layoutWeight(1)
              .height(16)
            }, (frac: number, idx: number) => String(idx) + ':' + String(Math.round(frac * 100)))
          }
          .width('100%')
          .height(22)
          .alignItems(VerticalAlign.Bottom)
        } else {
          Blank().height(22)
        }

        Text(
          this.paceText() ||
            (this.resources.todaySummary.projected > 0
              ? tr('overview_tiles_projected').replace('{count}', TokenFormat.count(this.resources.todaySummary.projected))
              : tr('resources_tab_usage'))
        )
          .fontSize(Tokens.typeSize('label', this.isCompact))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(this.paceColor())
          .maxLines(2)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
    }
    .layoutWeight(1)
    .constraintSize({ minHeight: 114 })
    .align(Alignment.TopStart)
    .padding(Tokens.spaceM)
    .backgroundColor(this.resources.section === 'usage' ? Colors.selection : Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .border({
      width: this.resources.section === 'usage' ? 0.75 : PhoneStyle.surfaceEdgeWidth(0.5),
      color: this.resources.section === 'usage' ? Colors.link : PhoneStyle.cardBorder(this.env.dark),
      radius: PhoneStyle.cardRadius
    })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .accessibilityText(
      tr('resources_tile_today_usage') + ': ' + this.todayTokensText() +
        (this.paceText() ? ', ' + this.paceText() : '')
    )
    .onClick(() => this.selectSection('usage'))
    .id('resources.tile.usage')
  }

  @Builder summaryTileComputers() {
    Button({ type: ButtonType.Normal, stateEffect: false }) {
      Column({ space: Tokens.spaceXs }) {
        Text(tr('resources_tile_computers'))
          .fontSize(Tokens.typeSize('label', this.isCompact))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.secondary)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })

        Text(
          !this.resources.fleetSummary.missingOwners && this.resources.fleetSummary.totalCount > 0
            ? String(this.resources.fleetSummary.onlineCount) + '/' + String(this.resources.fleetSummary.totalCount)
            : '—'
        )
          .fontSize(Tokens.typeSize('metricCompact', this.isCompact))
          .minFontScale(Tokens.typeMinScale('metricCompact'))
          .maxFontScale(Tokens.typeMaxScale('metricCompact'))
          .fontWeight(FontWeight.Bold)
          .fontColor(this.resources.fleetSummary.anyCritical ? Colors.danger : Colors.ink)
          .fontFeature(Tokens.tabularNumerals)
          .maxLines(1)

        if (this.resources.fleetSummary.cpuPercent !== null || this.resources.fleetSummary.memoryPercent !== null) {
          Column({ space: 3 }) {
            if (this.resources.fleetSummary.cpuPercent !== null) {
              Row({ space: 4 }) {
                Text('CPU').fontSize('10vp').minFontScale(1).maxFontScale(1.15).maxLines(1).fontWeight(FontWeight.Medium).fontColor(Colors.secondary).constraintSize({ minWidth: 30 }).flexShrink(0)
                Column() {
                  this.miniProgressBar(
                    (): number => this.resources.fleetSummary.cpuPercent ?? 0,
                    (): ResourceColor => this.cpuMeterColor(this.resources.fleetSummary.cpuPercent ?? 0)
                  )
                }.layoutWeight(1)
              }.width('100%').alignItems(VerticalAlign.Center)
            }
            if (this.resources.fleetSummary.memoryPercent !== null) {
              Row({ space: 4 }) {
                Text('MEM').fontSize('10vp').minFontScale(1).maxFontScale(1.15).maxLines(1).fontWeight(FontWeight.Medium).fontColor(Colors.secondary).constraintSize({ minWidth: 30 }).flexShrink(0)
                Column() {
                  this.miniProgressBar(
                    (): number => this.resources.fleetSummary.memoryPercent ?? 0,
                    (): ResourceColor => this.memoryMeterColor(this.resources.fleetSummary.memoryPercent ?? 0)
                  )
                }.layoutWeight(1)
              }.width('100%').alignItems(VerticalAlign.Center)
            }
          }
          .width('100%')
          .constraintSize({ minHeight: 22 })
          .justifyContent(FlexAlign.Center)
        } else if (!this.resources.fleetSummary.missingOwners) {
          Column() {
            this.miniProgressBar(
              (): number => this.resources.fleetSummary.totalCount > 0
                ? (this.resources.fleetSummary.onlineCount * 100) / this.resources.fleetSummary.totalCount
                : 0,
              (): ResourceColor => this.resources.fleetSummary.anyCritical
                ? Colors.danger
                : this.resources.fleetSummary.onlineCount < this.resources.fleetSummary.totalCount
                  ? Colors.working
                  : Colors.secondary
            )
          }
          .width('100%')
          .constraintSize({ minHeight: 22 })
          .justifyContent(FlexAlign.Center)
        } else {
          Blank().height(22)
        }

        Text(this.fleetStatusText())
          .fontSize(Tokens.typeSize('label', this.isCompact))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(this.fleetStatusColor())
          .maxLines(2)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
    }
    .layoutWeight(1)
    .constraintSize({ minHeight: 114 })
    .align(Alignment.TopStart)
    .padding(Tokens.spaceM)
    .backgroundColor(this.resources.section === 'computers' ? Colors.selection : Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .border({
      width: this.resources.section === 'computers' ? 0.75 : PhoneStyle.surfaceEdgeWidth(0.5),
      color: this.resources.section === 'computers' ? Colors.link : PhoneStyle.cardBorder(this.env.dark),
      radius: PhoneStyle.cardRadius
    })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .accessibilityText(
      tr('resources_tile_computers') + ': ' +
        (this.resources.fleetSummary.missingOwners ? '' : this.resources.fleetSummary.totalCount > 0
          ? tr('resources_tile_online')
              .replace('{online}', String(this.resources.fleetSummary.onlineCount))
              .replace('{total}', String(this.resources.fleetSummary.totalCount)) + ', '
          : '0, ') +
        this.fleetStatusText() +
        (this.resources.fleetSummary.cpuPercent !== null || this.resources.fleetSummary.memoryPercent !== null
          ? ', ' + fleetReadingLabel(this.resources.fleetSummary) : '')
    )
    .onClick(() => this.selectSection('computers'))
    .id('resources.tile.computers')
  }

  private quotaAccessibility(): string {
    const quota = this.resources.tightestQuota;
    const heading = tr('resources_tile_tightest_quota');
    if (quota) {
      const remaining = tr('resources_tile_quota_left').replace('{percent}', String(quota.remainingPercent));
      return [heading, remaining, quota.accountName, quota.accountLabel].filter((item: string) => !!item).join(' · ');
    }
    const message = this.resources.quotaLoaded
      ? (this.resources.quotaError ? tr('resources_tile_quota_unavailable') : tr('resources_tile_no_quotas'))
      : tr('resources_tile_loading');
    return heading + ' · ' + message;
  }

  @Builder summaryTileQuota() {
    Button({ type: ButtonType.Normal, stateEffect: false }) {
      Column({ space: Tokens.spaceXs }) {
        Text(tr('resources_tile_tightest_quota'))
          .fontSize(Tokens.typeSize('label', this.isCompact))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.secondary)
          .maxLines(2)
          .textOverflow({ overflow: TextOverflow.Ellipsis })

        if (this.resources.tightestQuota) {
          Text(tr('resources_tile_quota_left').replace('{percent}', String(this.resources.tightestQuota?.remainingPercent ?? 0)))
            .fontSize(Tokens.typeSize('metricCompact', this.isCompact))
            .minFontScale(Tokens.typeMinScale('metricCompact'))
            .maxFontScale(Tokens.typeMaxScale('metricCompact'))
            .fontWeight(FontWeight.Bold)
            .fontColor(this.quotaToneColor(this.resources.tightestQuota?.tone ?? 'calm'))
            .fontFeature(Tokens.tabularNumerals)
            .maxLines(1)

          Text((this.resources.tightestQuota?.accountName || '') +
            (this.resources.tightestQuota?.windowLabel ? ' · ' + this.resources.tightestQuota?.windowLabel : ''))
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })

          if (this.resources.tightestQuota?.accountLabel) {
            QuotaAccountLabel({ label: this.resources.tightestQuota?.accountLabel || '', compact: this.isCompact })
          }
          Text(this.quotaResetText(this.resources.tightestQuota) || ' ')
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        } else {
          Text('—')
            .fontSize(Tokens.typeSize('metricCompact', this.isCompact))
            .minFontScale(Tokens.typeMinScale('metricCompact'))
            .maxFontScale(Tokens.typeMaxScale('metricCompact'))
            .fontWeight(FontWeight.Bold)
            .fontColor(Colors.ink)
          Blank().height(8)
          Text(
            this.resources.quotaLoaded
              ? (this.resources.quotaError ? tr('resources_tile_quota_unavailable') : tr('resources_tile_no_quotas'))
              : tr('resources_tile_loading')
          )
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.secondary)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
    }
    .layoutWeight(1)
    .constraintSize({ minHeight: 114 })
    .align(Alignment.TopStart)
    .padding(Tokens.spaceM)
    .backgroundColor(this.resources.section === 'quotas' ? Colors.selection : Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .border({
      width: this.resources.section === 'quotas' ? 0.75 : PhoneStyle.surfaceEdgeWidth(0.5),
      color: this.resources.section === 'quotas' ? Colors.link : PhoneStyle.cardBorder(this.env.dark),
      radius: PhoneStyle.cardRadius
    })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .accessibilityText(this.quotaAccessibility())
    .onClick(() => this.selectSection('quotas'))
    .id('resources.tile.quotas')
  }

  @Builder sectionSegmentBar() {
    Row({ space: Tokens.spaceXxs }) {
      ForEach(['usage', 'computers', 'quotas'], (sec: ResourcesSection) => {
        Button({ type: ButtonType.Normal }) {
          Text(this.sectionLabel(sec))
            .fontSize(Tokens.typeSize('caption', this.isCompact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(this.resources.section === sec ? FontWeight.Bold : FontWeight.Medium)
            .fontColor(this.resources.section === sec ? Colors.ink : Colors.secondary)
            .maxLines(1)
        }
        .layoutWeight(1)
        .constraintSize({ minHeight: 34 })
        .responseRegion({ x: 0, y: -5, width: '100%', height: Tokens.controlBar })
        .padding({ left: Tokens.spaceS, right: Tokens.spaceS })
        .backgroundColor(this.resources.section === sec ? (this.env.dark ? Colors.sheetCard : Colors.surface) : Color.Transparent)
        .borderRadius(Tokens.radiusControl - 1)
        .border({
          width: this.resources.section === sec && this.env.dark ? PhoneStyle.surfaceEdgeWidth(0.5) : 0,
          color: Colors.divider,
          radius: Tokens.radiusControl - 1
        })
        .shadow(this.resources.section === sec ? PhoneStyle.cardElevation(this.env.dark) : { radius: 0, color: Color.Transparent })
        .accessibilitySelected(this.resources.section === sec)
        .accessibilityText(this.sectionLabel(sec))
        .onClick(() => this.selectSection(sec))
        .id('resources.segment.' + sec)
      }, (sec: ResourcesSection) => sec)
    }
    .width('100%')
    .padding(3)
    .backgroundColor(this.env.dark ? Colors.canvas : Colors.control)
    .border({
      width: this.env.dark ? PhoneStyle.surfaceEdgeWidth(0.5) : 0,
      color: Colors.divider,
      radius: Tokens.radiusControl
    })
    .borderRadius(Tokens.radiusControl)
  }

  build() {
    Column({ space: 0 }) {
      Column({ space: Tokens.spaceM }) {
        if (this.env.fontScale >= 2.2 || (this.paneWidth > 0 && this.paneWidth < 320)) {
          Column({ space: Tokens.spaceS }) {
            Row() { this.summaryTileToday() }.width('100%')
            Row() { this.summaryTileComputers() }.width('100%')
            Row() { this.summaryTileQuota() }.width('100%')
          }.width('100%')
        } else if ((this.paneWidth > 0 && this.paneWidth < 420) || this.env.fontScale >= 1.6) {
          Column({ space: Tokens.spaceS }) {
            Row({ space: Tokens.spaceS }) {
              this.summaryTileToday()
              this.summaryTileComputers()
            }.width('100%')
            Row() {
              this.summaryTileQuota()
            }.width('100%')
          }.width('100%')
        } else {
          Row({ space: Tokens.spaceS }) {
            this.summaryTileToday()
            this.summaryTileComputers()
            this.summaryTileQuota()
          }
          .width('100%')
          .alignItems(VerticalAlign.Top)
        }

        this.sectionSegmentBar()
      }
      .width('100%')
      .padding({ left: this.sidePadding(), right: this.sidePadding(), top: 28, bottom: Tokens.spaceS })

      if (this.resources.section === 'usage') {
        Scroll() {
          Column({ space: Tokens.spaceM }) {
            TokenUsageSheet({ model: this.model, embedded: true })
          }
          .width('100%')
          .padding({ left: this.sidePadding(), right: this.sidePadding(), top: Tokens.spaceXs, bottom: Tokens.spaceXl })
        }
        .width('100%')
        .layoutWeight(1)
        .scrollBar(BarState.Off)
        .align(Alignment.TopStart)
        .id('resources.section.usage')
      } else if (this.resources.section === 'computers') {
        Column() {
          MachineDirectory({
            model: this.model,
            active: this.active && this.resources.section === 'computers',
            onMachine: (row: ResourceRow) => this.dispatchMachineAction('machine', row),
            onDetails: (row: ResourceRow) => this.dispatchMachineAction('details', row),
            onComputer: (row: ResourceRow) => this.dispatchMachineAction('computer', row),
            onComputerUnlock: (row: ResourceRow) => this.dispatchMachineAction('computer_unlock', row),
            onManage: () => this.dispatchMachineAction('manage'),
            onSession: (row: ResourceRow) => this.dispatchMachineAction('session', row),
            onStorageMap: (row: ResourceRow) => this.dispatchMachineAction('storage_map', row),
            onTerminals: (row: ResourceRow) => this.dispatchMachineAction('terminals', row)
          })
        }
        .width('100%')
        .layoutWeight(1)
        .id('resources.section.computers')
      } else {
        Scroll() {
          Column({ space: Tokens.spaceM }) {
            PersonaSectionLabel({ text: tr('sub_usage_heading') })
            if (this.resources.subscriptions.accounts.length > 0) {
              MachineSubscriptionCards({
                source: this.resources.subscriptions,
                model: this.model,
                active: this.active && this.resources.section === 'quotas'
              })
            } else {
              Column({ space: Tokens.spaceS }) {
                SymbolGlyph(Symbols.health)
                  .fontSize('28vp')
                  .fontColor([Colors.tertiary])
                Text(tr('resources_tile_no_quotas'))
                  .fontSize(Tokens.typeSize('secondary', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.secondary)
                  .textAlign(TextAlign.Center)
              }
              .width('100%')
              .padding(Tokens.spaceXl)
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
            }
          }
          .width('100%')
          .padding({ left: this.sidePadding(), right: this.sidePadding(), top: Tokens.spaceXs, bottom: Tokens.spaceXl })
          .alignItems(HorizontalAlign.Start)
        }
        .width('100%')
        .layoutWeight(1)
        .scrollBar(BarState.Off)
        .align(Alignment.TopStart)
        .id('resources.section.quotas')
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.grouped)
    .onAreaChange((_old: Area, area: Area) => {
      const w = Number(area.width);
      if (Number.isFinite(w) && w > 0 && Math.abs(w - this.paneWidth) > 0.5) {
        this.paneWidth = w;
      }
    })
    .id('resources.page')
  }
}
