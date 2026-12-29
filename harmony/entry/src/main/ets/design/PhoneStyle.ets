import { Colors } from './Colors';
import { ButtonStyles } from './Controls';
import { Motion } from './Motion';
import { MotionTokens } from '../core/MotionTokens';
import type { CraftElevationTier } from '../core/VisualCraft';
import { computeSurfaceCraft } from '../core/VisualCraft';
import { PhoneOutlineIcon } from './PhoneOutlineIcon';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { Haptics } from '../platform/Haptics';
import { Tokens } from './Tokens';

// Compact iPhone's inset lists share their margins, hierarchy and grouped surfaces with the phone shell.
export class PhoneStyle {
  static surfaceShadow(fallback: ShadowOptions, dark: boolean = false, tier: CraftElevationTier = 'card'): ShadowOptions {
    const spec = computeSurfaceCraft(Colors.styleID, dark, tier);
    if (Colors.styleID === 'clay') {
      return {
        radius: spec.primaryShadow.radius,
        color: Colors.styleShadow,
        offsetX: spec.primaryShadow.offsetX,
        offsetY: spec.primaryShadow.offsetY
      };
    }
    if (Colors.styleID === 'beautiful') {
      return {
        radius: spec.primaryShadow.radius,
        color: Colors.beautifulAmbientShadow,
        offsetX: spec.primaryShadow.offsetX,
        offsetY: spec.primaryShadow.offsetY
      };
    }
    if (Colors.styleID === 'island') return { radius: 20, color: Colors.styleShadow, offsetY: 10 };
    if (Colors.styleID === 'lark') return { radius: 0, color: Color.Transparent };
    return fallback;
  }
  static secondaryShadow(dark: boolean, tier: CraftElevationTier = 'card'): ShadowOptions | undefined {
    const spec = computeSurfaceCraft(Colors.styleID, dark, tier);
    if (!spec.secondaryShadow) return undefined;
    const color: ResourceColor = Colors.styleID === 'clay'
      ? Colors.clayTopHighlight
      : Colors.beautifulKeyShadow;
    return {
      radius: spec.secondaryShadow.radius,
      color: color,
      offsetX: spec.secondaryShadow.offsetX,
      offsetY: spec.secondaryShadow.offsetY
    };
  }
  static hasDualShadow(tier: CraftElevationTier = 'card'): boolean {
    return computeSurfaceCraft(Colors.styleID, false, tier).hasDualShadow;
  }
  static usesBlurMaterial(styleId: string = Colors.styleID): boolean {
    return styleId === 'glass' || styleId === 'beautiful';
  }
  static specularTopRimColor(capsule: boolean = false): ResourceColor {
    if (Colors.styleID === 'beautiful') {
      return capsule ? Colors.beautifulCapsuleSpecular : Colors.beautifulSpecularTop;
    }
    if (Colors.styleID === 'clay') return Colors.clayRim;
    return Color.Transparent;
  }
  static hasSpecularTopRim(): boolean {
    return Colors.styleID === 'beautiful' || Colors.styleID === 'clay';
  }
  static cardElevation(dark: boolean): ShadowOptions {
    return PhoneStyle.surfaceShadow({ radius: 0, color: Color.Transparent }, dark, 'card');
  }
  static floatingElevation(dark: boolean): ShadowOptions {
    return PhoneStyle.surfaceShadow({
      radius: dark ? 14 : 12,
      color: $r('app.color.persona_floating_shadow'),
      offsetY: dark ? 4 : 3
    }, dark, 'floating');
  }
  static heroElevation(dark: boolean): ShadowOptions {
    return PhoneStyle.surfaceShadow({
      radius: dark ? 18 : 16,
      color: $r('app.color.persona_hero_shadow'),
      offsetY: dark ? 6 : 4
    }, dark, 'hero');
  }
  static cardBorder(dark: boolean): ResourceColor {
    if (Colors.styleID === 'beautiful') return Colors.beautifulCardRing;
    if (Colors.styleID === 'clay') return Colors.styleEdge || Colors.clayRim;
    return Colors.styleEdge || (dark ? Colors.divider : Colors.hairlineGlass);
  }
  static floatingBorder(dark: boolean): ResourceColor {
    if (Colors.styleID === 'beautiful') return Colors.beautifulRaisedRing;
    if (Colors.styleID === 'clay') return Colors.styleEdge || Colors.clayRim;
    return Colors.styleEdge || (dark ? Colors.glassRim : Colors.hairlineGlass);
  }
  static surfaceEdgeWidth(fallback: number): number {
    return Colors.styleID === 'clay' || Colors.styleID === 'beautiful' ? 1 : Colors.styleID === 'island' ? 0 : fallback;
  }
  static readonly page: number = 16;
  static readonly cardRadius: number = 15;
  static readonly inset: number = 14;
  static readonly detailListTop: number = 36;
  static readonly rowHeight: number = 48;
  static readonly bar: number = 44;
  static readonly tabBarBadgeSize: number = 18;
  static readonly tabBarBadgeRing: number = 2;
  static readonly tabBarBadgeInset: number = 4;
  static readonly title: number = 34;
  static readonly recapSheetWidth: Dimension = '96%';
  static readonly recapSheetHeight: string = '55%';
  static readonly recapSheetSurfaceHeight: string = 'calc(100% - 8vp)';
  static readonly recapSheetRadius: number = 44;
  static readonly recapBarHeight: number = 58;
  static readonly recapTitleMaxScale: number = 1.2;
  static recapCloseGlyph(scale: number): string { return String(PhoneStyle.formSize(24.5, 30.5, scale)) + 'vp'; }

  // Grouped form controls follow the capped interface text, including their vertical padding.
  static formSize(regular: number, largest: number, scale: number): number {
    const progress = Math.max(0, Math.min(1, (scale - 1) / (Tokens.interfaceFontMaxScale - 1)));
    return regular + (largest - regular) * progress;
  }
  static scaledMetric(regular: number, largest: number, scale: number): number {
    if (scale < 1) {
      return regular * Math.max(0.88, scale);
    }
    return PhoneStyle.formSize(regular, largest, scale);
  }
  // The example form uses the native body and footnote line boxes while preserving the chosen text size.
  static settingsExampleLineHeight(regular: number, largest: number, scale: number): string {
    return String(PhoneStyle.formSize(regular,largest,scale)*Math.min(scale,1))+'vp';
  }
  // The compact sidebar uses the capped body metric for both symbols and touch targets.
  static sidebarMetric(points: number, scale: number): number { return points * Math.min(scale,57.85/44); }
  static groupedRowHeight(scale: number): number { return PhoneStyle.formSize(52, 59, scale); }
  static readonly settingsGroupRadius: number = 28;
  static get settingsLabel(): ResourceColor {
    return Colors.systemControls && Colors.styleID === 'glass' ? $r('app.color.persona_switcher_ink') : Colors.ink;
  }
  static get settingsSecondary(): ResourceColor {
    return Colors.systemControls && Colors.styleID === 'glass' ? $r('app.color.project_card_secondary') : Colors.secondary;
  }
  static get settingsSeparator(): ResourceColor {
    return Colors.systemControls && Colors.styleID === 'glass' ? $r('app.color.phone_settings_separator') : Colors.divider;
  }

}

export type NavigationMark = 'navigationBack' | 'navigationClose' | 'navigationHistory';

@ComponentV2
export struct PhoneNavigationIcon {
  @Require @Param mark: NavigationMark;
  @Param tint: ResourceColor = Colors.ink;
  @Local private environment: NativeEnvironment = nativeEnvironment;

  build() {
    if (this.mark === 'navigationHistory') {
      Column({ space: 4 }) {
        Row().width(18).height(2).borderRadius(1).backgroundColor(this.tint)
        Row().width(12).height(2).borderRadius(1).backgroundColor(this.tint)
      }.alignItems(HorizontalAlign.Start).justifyContent(FlexAlign.Center).accessibilityLevel('no')
    } else {
      PhoneOutlineIcon({name:this.mark,color:this.tint,iconScale:PhoneStyle.formSize(1,1.25,this.environment.fontScale)})
    }
  }
}

@ComponentV2
export struct PhoneIconButton {
  @Require @Param symbol: Resource | NavigationMark;
  @Require @Param label: string;
  @Param identity: string = '';
  @Param controlDiameter: number = PhoneStyle.bar;
  @Param tint: ResourceColor = Colors.ink;
  @Param elevated: boolean = false;
  @Param active: boolean = true;
  @Event action: () => void = () => {};
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private pressed: boolean = false;
  build() {
    Button({ type: ButtonType.Circle }) {
      if (typeof this.symbol === 'string') {
        PhoneNavigationIcon({mark:this.symbol,tint:this.tint})
      } else {
        SymbolGlyph(this.symbol).fontSize(String(19 * this.controlDiameter / PhoneStyle.bar) + 'vp').fontColor([this.tint])
      }
    }.width(this.controlDiameter).height(this.controlDiameter).padding(0)
      .responseRegion(ButtonStyles.touchRegion(this.controlDiameter))
      .backgroundColor(this.elevated ? Colors.sheetControl : PhoneStyle.usesBlurMaterial() ? (Colors.styleID === 'beautiful' ? Colors.beautifulSurface : Colors.elevatedGlass) : Colors.surface)
      .backgroundBlurStyle(!this.elevated && PhoneStyle.usesBlurMaterial() ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
      .border({ width: PhoneStyle.surfaceEdgeWidth(.5), color: this.elevated ? Colors.pairControlRim : PhoneStyle.floatingBorder(this.env.dark), radius: this.controlDiameter / 2 })
      .shadow(PhoneStyle.floatingElevation(this.env.dark))
      .scale({ x: this.pressed ? MotionTokens.pressScale : 1, y: this.pressed ? MotionTokens.pressScale : 1 })
      .animation(Motion.release(this.env.reduceMotion))
      .onTouch((event: TouchEvent) => {
        if (event.type === TouchType.Down) {
          this.pressed = true;
          Haptics.tick();
        } else if (event.type === TouchType.Up || event.type === TouchType.Cancel) {
          this.pressed = false;
        }
      })
      .accessibilityText(this.label).bindTips(this.label).enabled(this.active).onClick(() => { Haptics.tap(); this.action(); }).id(this.identity)
  }
}

/**
 * Secondary elevation underlay + 1vp specular top hairline rim for Clay (top-left warm highlight)
 * and BeautifulUI (key + ambient stacked elevation + 1vp specular top rim).
 */
@ComponentV2
export struct CraftDualShadowUnderlay {
  @Param radius: number = PhoneStyle.cardRadius;
  @Param fillColor: ResourceColor = Colors.surface;
  @Param tier: CraftElevationTier = 'card';
  @Local private env: NativeEnvironment = nativeEnvironment;

  build() {
    if (PhoneStyle.hasDualShadow(this.tier)) {
      Rect()
        .width('100%')
        .height('100%')
        .radius(this.radius)
        .fill(this.fillColor)
        .shadow(PhoneStyle.secondaryShadow(this.env.dark, this.tier) ?? { radius: 0, color: Color.Transparent })
        .hitTestBehavior(HitTestMode.None)
        .accessibilityLevel('no')
    }
  }
}

/**
 * 1vp specular top hairline highlight for BeautifulUI cards, composer, and primary/accent capsules.
 */
@ComponentV2
export struct CraftSpecularTopRim {
  @Param radius: number = PhoneStyle.cardRadius;
  @Param capsule: boolean = false;
  @Param forceVisible: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  @Computed get active(): boolean {
    return this.forceVisible || PhoneStyle.hasSpecularTopRim();
  }

  private rimColor(): ResourceColor {
    const _dark = this.env.dark;
    if (this.capsule) return Colors.beautifulCapsuleSpecular;
    if (this.forceVisible && !PhoneStyle.hasSpecularTopRim()) return Colors.beautifulSpecularTop;
    return PhoneStyle.specularTopRimColor(false);
  }

  build() {
    if (this.active) {
      Row() {
        Row()
          .width('100%')
          .height(1)
          .linearGradient({
            direction: GradientDirection.Right,
            colors: [
              [Color.Transparent, 0],
              [this.rimColor(), 0.14],
              [this.rimColor(), 0.86],
              [Color.Transparent, 1]
            ]
          })
      }
      .width('100%')
      .height(1)
      .padding({ left: Math.min(this.radius * 0.4, 10), right: Math.min(this.radius * 0.4, 10) })
      .hitTestBehavior(HitTestMode.None)
      .accessibilityLevel('no')
    }
  }
}

@ComponentV2
export struct PhoneSectionTitle {
  @Require @Param text: string;
  @Param trailing: string = '';
  @Local private env: NativeEnvironment = nativeEnvironment;
  build() {
    Flex({wrap:FlexWrap.Wrap,alignItems:ItemAlign.Center,alignContent:FlexAlign.Center}) {
      Text(this.text)
        .fontSize(Tokens.typeSize('sectionHeader', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('sectionHeader'))
        .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
        .lineHeight(Tokens.typeLineHeightVp('sectionHeader', this.env.fontScale, this.env.isCompactSlab))
        .fontWeight(600)
        .fontColor(Colors.secondary).flexGrow(1).margin({right:6})
      if (this.trailing) Text(this.trailing).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption)).fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
    }.width('100%').padding({ left: 6, right: 6, top: 14, bottom: 7 })
  }
}

@ComponentV2
export struct PhoneSettingsRow {
  @Require @Param label: string;
  @Param elevated: boolean = false;
  @Param insetGrouped: boolean = false;
  @Require @Param symbol: Resource;
  @Param artwork:Resource|undefined=undefined;
  @Require @Param tint: ResourceColor;
  @Param identity: string = '';
  @Param detail: string = '';
  @Param last: boolean = false;
  @Event action: () => void = () => {};
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private pressed: boolean = false;
  @Computed get symbolScale():number { return Math.min(this.env.fontScale,Tokens.interfaceFontMaxScale); }
  build() {
    Column() {
      Row({ space: PhoneStyle.formSize(8,5,this.env.fontScale) }) {
        if (this.artwork) {
          Image(this.artwork).supportSvg2(true).colorFilter(this.tint)
            .width(40*this.symbolScale).height(28*this.symbolScale).objectFit(ImageFit.Contain).accessibilityLevel('no')
        } else {
          SymbolGlyph(this.symbol).fontSize(String(24*this.symbolScale)+'vp').fontColor([this.tint])
            .width(40*this.symbolScale).height(28*this.symbolScale).accessibilityLevel('no')
        }
        Flex({wrap:FlexWrap.Wrap,alignItems:ItemAlign.Center,alignContent:FlexAlign.Center}) {
          Text(this.label)
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(this.insetGrouped ? PhoneStyle.settingsLabel : Colors.ink)
            .flexGrow(1).margin({right:4})
          if (this.detail) Text(this.detail).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
        }.layoutWeight(1)
        if (this.insetGrouped) {
          PhoneOutlineIcon({name:'forward',color:Colors.secondary})
            .scale({x:this.symbolScale,y:this.symbolScale}).accessibilityLevel('no')
        } else SymbolGlyph($r('sys.symbol.chevron_right')).fontSize(String(PhoneStyle.scaledMetric(14, 17, this.env.fontScale)) + 'vp').fontColor([Colors.secondary])
      }.width('100%').constraintSize({ minHeight: PhoneStyle.groupedRowHeight(this.env.fontScale) })
        .padding({ left: PhoneStyle.formSize(12,9,this.env.fontScale), right: this.insetGrouped ? 22 : 14, top: 5, bottom: 5 })
      if (!this.last) Divider().color(this.insetGrouped ? PhoneStyle.settingsSeparator : Colors.divider).strokeWidth(0.5)
        .margin({ left: PhoneStyle.formSize(60,68,this.env.fontScale),right:this.insetGrouped ? 20 : 0 })
    }.width('100%')
      .backgroundColor(this.pressed ? Colors.pressOverlay : Colors.card(this.elevated))
      .animation(Motion.press(this.env.reduceMotion))
      .onTouch((event: TouchEvent) => {
        if (event.type === TouchType.Down) this.pressed = true;
        else if (event.type === TouchType.Up || event.type === TouchType.Cancel) this.pressed = false;
      })
      .accessibilityGroup(true)
      .accessibilityText(this.label + (this.detail ? ' · ' + this.detail : ''))
      .onClick(() => { Haptics.tap(); this.action(); }).id(this.identity)
  }
}

/**
 * Opaque ringed count badge matching iOS `TabBarCount` (#45424):
 * crisp solid fill, tabular white digits, and a cutout ring matching the host surface
 * so underlying strokes never bleed through in light or OLED dark mode.
 */
@ComponentV2
export struct TabBarCount {
  @Require @Param count: number;
  @Param label: string = '';
  @Param ring: ResourceColor = Colors.canvas;
  @Param fill: ResourceColor = Colors.tabBarBadge;
  @Param ink: ResourceColor = Colors.tabBarBadgeInk;
  @Param decorative: boolean = false;
  @Param identity: string = '';
  @Local private env: NativeEnvironment = nativeEnvironment;

  @Computed get badgeText(): string {
    return this.count > 99 ? '99+' : String(this.count);
  }

  build() {
    if (this.count > 0) {
      Stack({ alignContent: Alignment.Center }) {
        Text(this.badgeText)
          .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(FontWeight.Bold)
          .fontColor(this.ink)
          .maxLines(1)
          .textAlign(TextAlign.Center)
          .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
          .constraintSize({ minWidth: PhoneStyle.tabBarBadgeSize, minHeight: PhoneStyle.tabBarBadgeSize })
          .backgroundColor(this.fill)
          .borderRadius(Tokens.radiusCapsule)
      }
      .padding(PhoneStyle.tabBarBadgeRing)
      .backgroundColor(this.ring)
      .borderRadius(Tokens.radiusCapsule)
      .hitTestBehavior(HitTestMode.None)
      .accessibilityLevel(this.decorative ? 'no' : 'auto')
      .accessibilityText(this.decorative ? '' : (this.label || String(this.count)))
      .id(this.identity)
    }
  }
}
