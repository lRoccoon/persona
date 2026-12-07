package persona.core.designsystem

import android.content.Context
import android.os.Build
import android.os.PowerManager
import androidx.annotation.MainThread
import androidx.annotation.StringRes
import androidx.compose.runtime.Composable
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.res.stringResource
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import persona.core.contracts.api.PersonaManifest

/**
 * The three interface styles (Settings › Interface style). Pages are written once against the components in this module;
 * each style supplies its own tokens, component skins and app chrome. Light and dark follow the system unless
 * Light/dark ([ColorSchemeChoice]) pins one; the accent can be another theme color ([ThemeColor]).
 */
enum class AppStyle(val key: String, @StringRes val labelRes: Int, @StringRes val summaryRes: Int) {
    Glass("glass", R.string.designsystem_style_glass, R.string.designsystem_style_glass_summary),
    Brief("brief", R.string.designsystem_style_brief, R.string.designsystem_style_brief_summary),
    Board("board", R.string.designsystem_style_board, R.string.designsystem_style_board_summary);

    val label: String @Composable get() = stringResource(labelRes)
    val summary: String @Composable get() = stringResource(summaryRes)

    companion object {
        val Default = Glass
        fun fromKey(key: String?): AppStyle = entries.firstOrNull { it.key == key } ?: Default
    }
}

/** What the user asked for in the glass style; the device and the frame monitor can still lower it. */
enum class GlassPreference(val key: String, @StringRes val labelRes: Int) {
    Auto("auto", R.string.designsystem_glass_auto), Reduced("reduced", R.string.designsystem_glass_reduced);

    val label: String @Composable get() = stringResource(labelRes)

    companion object { fun fromKey(key: String?) = entries.firstOrNull { it.key == key } ?: Auto }
}

/** How glass is drawn: refraction (API 33+), plain blur, or opaque tinted panels. */
enum class GlassLevel { Liquid, Frosted, Solid }

/** Retired choices cannot return; unknown package ids keep their intent and draw the default until available. */
internal fun restoredPersonaId(id: String?): String =
    id?.takeUnless { it.isBlank() || it in PersonaManifest.RETIRED_IDS } ?: PersonaDesign.Default.id

enum class SidebarLayout(val key: String) {
    Separate("separate"),
    Merged("merged");

    companion object {
        /** Parses an explicitly saved layout choice, or null when unset/unknown. */
        fun fromKeyOrNull(key: String?): SidebarLayout? = entries.firstOrNull { it.key == key }

        /**
         * Resolves the layout in effect for a window width class (matching iOS `NavigationLayout.effective`):
         * an explicit user choice wins; otherwise regular windows (tablets / unfolded foldables) default to
         * [Merged] and compact screens default to [Separate].
         */
        fun effective(picked: SidebarLayout?, regular: Boolean): SidebarLayout =
            picked ?: if (regular) Merged else Separate

        /** Backward-compatible compact fallback when window size class is unavailable. */
        fun fromKey(key: String?): SidebarLayout = fromKeyOrNull(key) ?: Separate
    }
}

/** Coding Agent avatar backdrop preference: bare colored mark (default) or inside a circular card well. */
enum class AgentIconBackdrop(val key: String) {
    None("none"),
    Circle("circle");

    companion object {
        fun fromKey(key: String?): AgentIconBackdrop = entries.firstOrNull { it.key == key } ?: None
    }
}

/** Settings › Appearance › Sidebar icons (#10822): neutral monochrome ink (default) or per-page named color. */
enum class SidebarIconMode(val key: String) {
    Monochrome("monochrome"),
    Colored("colored");

    companion object {
        val Default = Monochrome
        fun fromKey(key: String?): SidebarIconMode = entries.firstOrNull { it.key == key } ?: Default
    }
}

/** Device-wide appearance choices; not tied to a hub, so they survive re-pairing. */
class AppStyleStore(context: Context) {
    private val app = context.applicationContext
    private val preferences = app.getSharedPreferences("persona-appearance", Context.MODE_PRIVATE)
    private val currentStyle = MutableStateFlow(AppStyle.fromKey(preferences.getString(KEY_STYLE, null)))
    private val currentGlass = MutableStateFlow(GlassPreference.fromKey(preferences.getString(KEY_GLASS, null)))
    private val glassBuild by lazy {
        val version = app.packageManager.getPackageInfo(app.packageName, 0).longVersionCode
        val sdk = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.BAKLAVA) Build.VERSION.SDK_INT_FULL else Build.VERSION.SDK_INT
        "$version:$sdk"
    }
    private val glassScope get() = "$glassBuild:${currentGlass.value.key}:"
    val style: StateFlow<AppStyle> = currentStyle.asStateFlow()
    val glass: StateFlow<GlassPreference> = currentGlass.asStateFlow()
    private val currentNativeInboxChats = MutableStateFlow(preferences.getBoolean(KEY_NATIVE_INBOX_CHATS, true))
    val nativeInboxChats: StateFlow<Boolean> = currentNativeInboxChats.asStateFlow()
    fun setNativeInboxChats(enabled: Boolean) {
        preferences.edit().putBoolean(KEY_NATIVE_INBOX_CHATS, enabled).apply()
        currentNativeInboxChats.value = enabled
    }
    /** Settings › Connectors › Lark: the optional Messages place on this device, independent of the current hub. */
    private val currentLarkHomeMessages = MutableStateFlow(preferences.getBoolean(KEY_LARK_HOME_MESSAGES, false))
    val larkHomeMessages: StateFlow<Boolean> = currentLarkHomeMessages.asStateFlow()
    fun setLarkHomeMessages(enabled: Boolean) {
        preferences.edit().putBoolean(KEY_LARK_HOME_MESSAGES, enabled).apply()
        currentLarkHomeMessages.value = enabled
    }

    /** Settings › Appearance: auto-open the "Needs you" tray on entering Main chat (#17100); off by default. */
    private val currentNeedsYouAutoOpen = MutableStateFlow(readNeedsYouAutoOpen())
    val needsYouAutoOpen: StateFlow<Boolean> = currentNeedsYouAutoOpen.asStateFlow()
    fun setNeedsYouAutoOpen(enabled: Boolean) {
        preferences.edit().apply {
            if (enabled) putBoolean(KEY_NEEDS_YOU_AUTO_OPEN, true) else remove(KEY_NEEDS_YOU_AUTO_OPEN)
        }.apply()
        currentNeedsYouAutoOpen.value = enabled
    }

    private fun readNeedsYouAutoOpen(): Boolean = try {
        preferences.getBoolean(KEY_NEEDS_YOU_AUTO_OPEN, false)
    } catch (_: ClassCastException) {
        false
    }

    /** Settings › Appearance: Return Key Sends in the chat composer (#8178); off by default. */
    private val currentReturnKeySends = MutableStateFlow(readReturnKeySends())
    val returnKeySends: StateFlow<Boolean> = currentReturnKeySends.asStateFlow()
    fun setReturnKeySends(enabled: Boolean) {
        preferences.edit().apply {
            if (enabled) putBoolean(KEY_RETURN_KEY_SENDS, true) else remove(KEY_RETURN_KEY_SENDS)
        }.apply()
        currentReturnKeySends.value = enabled
    }

    private fun readReturnKeySends(): Boolean = try {
        preferences.getBoolean(KEY_RETURN_KEY_SENDS, false)
    } catch (_: ClassCastException) {
        false
    }

    private val currentSidebarChoice = MutableStateFlow(SidebarLayout.fromKeyOrNull(preferences.getString(KEY_SIDEBAR, null)))
    /** Explicit device-local layout choice, or null when automatic (Merged on regular windows, Separate on compact). */
    val sidebarChoice: StateFlow<SidebarLayout?> = currentSidebarChoice.asStateFlow()

    /** Resolves the effective layout for a window with [regular] width class. */
    fun effectiveSidebar(regular: Boolean): SidebarLayout = SidebarLayout.effective(currentSidebarChoice.value, regular)

    private val currentSidebar = MutableStateFlow(SidebarLayout.effective(currentSidebarChoice.value, regular = false))
    val sidebar: StateFlow<SidebarLayout> = currentSidebar.asStateFlow()

    fun setSidebar(layout: SidebarLayout) {
        preferences.edit().putString(KEY_SIDEBAR, layout.key).apply()
        currentSidebarChoice.value = layout
        currentSidebar.value = layout
    }

    fun clearSidebarChoice() {
        preferences.edit().remove(KEY_SIDEBAR).apply()
        currentSidebarChoice.value = null
        currentSidebar.value = SidebarLayout.Separate
    }

    /** Settings › Appearance › Sidebar icons (#10822): Monochrome (default, stores no key) or Colored. */
    private val currentSidebarIconMode = MutableStateFlow(readSidebarIconMode())
    val sidebarIconMode: StateFlow<SidebarIconMode> = currentSidebarIconMode.asStateFlow()

    fun setSidebarIconMode(mode: SidebarIconMode) {
        preferences.edit().apply {
            if (mode == SidebarIconMode.Colored) putString(KEY_SIDEBAR_ICON_MODE, mode.key)
            else remove(KEY_SIDEBAR_ICON_MODE)
        }.apply()
        currentSidebarIconMode.value = mode
    }

    private fun readSidebarIconMode(): SidebarIconMode = try {
        SidebarIconMode.fromKey(preferences.getString(KEY_SIDEBAR_ICON_MODE, null))
    } catch (_: ClassCastException) {
        SidebarIconMode.Default
    }

    private val currentTheme = MutableStateFlow(preferences.getString(KEY_THEME, null))
    val themeKey: StateFlow<String?> = currentTheme.asStateFlow()
    fun setTheme(key: String?) {
        preferences.edit().putString(KEY_THEME, key).apply()
        currentTheme.value = key
    }
    private val currentPersona = MutableStateFlow(restoredPersonaId(preferences.getString(KEY_PERSONA, null)))
    /** Settings › Appearance › Persona look: a built-in's id or a hub package's ([PersonaStore]), kept while the package is away. */
    val personaId: StateFlow<String> = currentPersona.asStateFlow()
    private val currentFace = MutableStateFlow(PersonaDesign.fromId(currentPersona.value))
    /** The built-in face to draw: the chosen one, or the default while a package is chosen (it shows over this). */
    val face: StateFlow<PersonaDesign> = currentFace.asStateFlow()

    private val currentScheme = MutableStateFlow(ColorSchemeChoice.fromKey(preferences.getString(KEY_SCHEME, null)))
    /** Settings › Appearance › Light/Dark: the system's (the default), or always light or dark. */
    val scheme: StateFlow<ColorSchemeChoice> = currentScheme.asStateFlow()
    private val currentColor = MutableStateFlow(ThemeColor.fromKey(preferences.getString(KEY_COLOR, null)))
    /** Settings › Appearance › Theme color: the style's own (the default), the persona's, or a fixed accent. */
    val color: StateFlow<ThemeColor> = currentColor.asStateFlow()
    private val currentDensity = MutableStateFlow(LayoutDensity.fromKey(preferences.getString(KEY_DENSITY, null)))
    /** Settings › Appearance › Layout density: Standard (the default) or Compact, on this phone. */
    val density: StateFlow<LayoutDensity> = currentDensity.asStateFlow()

    private val currentAgentIconBackdrop = MutableStateFlow(AgentIconBackdrop.fromKey(preferences.getString(KEY_AGENT_ICON_BACKDROP, null)))
    /** Settings › Appearance › Agent icons: bare mark (None, default) or circular card well (Circle). */
    val agentIconBackdrop: StateFlow<AgentIconBackdrop> = currentAgentIconBackdrop.asStateFlow()

    fun setAgentIconBackdrop(choice: AgentIconBackdrop) {
        preferences.edit().apply {
            if (choice == AgentIconBackdrop.Circle) putString(KEY_AGENT_ICON_BACKDROP, choice.key)
            else remove(KEY_AGENT_ICON_BACKDROP)
        }.apply()
        currentAgentIconBackdrop.value = choice
    }

    private val currentAgentEngineBadge = MutableStateFlow(readAgentEngineBadge())
    /** Settings › Appearance › Hosting engine corner badge: shown by default. */
    val agentEngineBadge: StateFlow<Boolean> = currentAgentEngineBadge.asStateFlow()

    fun setAgentEngineBadge(enabled: Boolean) {
        preferences.edit().apply {
            if (enabled) remove(KEY_AGENT_ENGINE_BADGE) else putBoolean(KEY_AGENT_ENGINE_BADGE, false)
        }.apply()
        currentAgentEngineBadge.value = enabled
    }

    private fun readAgentEngineBadge(): Boolean = try {
        preferences.getBoolean(KEY_AGENT_ENGINE_BADGE, true)
    } catch (_: ClassCastException) {
        true
    }

    init {
        ActiveStyle.value = currentStyle.value
        AppAppearance.scheme = currentScheme.value
        LayoutDensity.apply(currentDensity.value)
    }

    fun setDensity(choice: LayoutDensity) {
        preferences.edit().putString(KEY_DENSITY, choice.key).apply()
        currentDensity.value = choice
        LayoutDensity.apply(choice)
    }

    fun setScheme(choice: ColorSchemeChoice) {
        preferences.edit().putString(KEY_SCHEME, choice.key).apply()
        currentScheme.value = choice
        AppAppearance.scheme = choice
    }

    fun setColor(choice: ThemeColor) {
        preferences.edit().putString(KEY_COLOR, choice.key).apply()
        currentColor.value = choice
    }

    fun setStyle(style: AppStyle) {
        preferences.edit().putString(KEY_STYLE, style.key).apply()
        currentStyle.value = style
        ActiveStyle.value = style
    }

    @MainThread
    fun setGlass(preference: GlassPreference) {
        preferences.edit().putString(KEY_GLASS, preference.key).remove(KEY_GLASS_CEILING).apply()
        currentGlass.value = preference
        GlassThrottle.preferenceChanged(this)
    }

    /** Restores the learned level before the main window draws its first frame. */
    @MainThread
    fun restoreGlassThrottle() {
        val saved = try {
            preferences.getString(KEY_GLASS_CEILING, null)
        } catch (_: ClassCastException) {
            null
        }
        val level = saved?.let { record ->
            val scope = glassScope
            GlassLevel.entries.firstOrNull { record == "$scope${it.name}" }
        }
        if (level == null && preferences.contains(KEY_GLASS_CEILING)) {
            preferences.edit().remove(KEY_GLASS_CEILING).apply()
        }
        GlassThrottle.restore(this, level ?: GlassLevel.Liquid)
    }

    internal fun saveGlassCeiling(level: GlassLevel) {
        preferences.edit().putString(KEY_GLASS_CEILING, "$glassScope${level.name}").apply()
    }

    fun setFace(design: PersonaDesign) = setPersonaId(design.id)

    /** Whether this phone chose a look itself (the key is written only by a choice): what moves up to a hub that keeps the choice. */
    val personaChosen: Boolean get() = preferences.contains(KEY_PERSONA)

    fun setPersonaId(id: String) {
        val restored = restoredPersonaId(id)
        preferences.edit().putString(KEY_PERSONA, restored).apply()
        currentPersona.value = restored
        currentFace.value = PersonaDesign.fromId(restored)
    }

    /** The level glass actually renders at, before any runtime downgrade. */
    fun deviceLevel(preference: GlassPreference): GlassLevel {
        val power = app.getSystemService(PowerManager::class.java)
        return when {
            preference == GlassPreference.Reduced || power?.isPowerSaveMode == true -> GlassLevel.Solid
            Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU -> GlassLevel.Liquid
            else -> GlassLevel.Frosted
        }
    }

    private companion object {
        const val KEY_SIDEBAR = "sidebar-layout"
        const val KEY_STYLE = "style"
        const val KEY_GLASS = "glass"
        const val KEY_GLASS_CEILING = "glass-ceiling-v1"
        const val KEY_PERSONA = "persona"
        const val KEY_THEME = "extension-theme"
        const val KEY_SCHEME = "scheme"
        const val KEY_COLOR = "color"
        const val KEY_DENSITY = "layout-density"
        const val KEY_NATIVE_INBOX_CHATS = "native-inbox-chats"
        const val KEY_LARK_HOME_MESSAGES = "integrations.lark.enabled"
        const val KEY_NEEDS_YOU_AUTO_OPEN = "needs_you_auto_open"
        const val KEY_RETURN_KEY_SENDS = "return_key_sends"
        const val KEY_AGENT_ICON_BACKDROP = "agent_icon_backdrop"
        const val KEY_AGENT_ENGINE_BADGE = "agent_engine_badge"
        const val KEY_SIDEBAR_ICON_MODE = "sidebar_icons"
    }
}

val LocalAppStyleStore = staticCompositionLocalOf<AppStyleStore?> { null }

/** Lowers glass for sustained missed frames and remembers the result for the current build, SDK, and preference. */
object GlassThrottle {
    val ceiling = mutableStateOf(GlassLevel.Liquid)

    @Volatile
    var evaluation = 0L
        private set

    private var store: AppStyleStore? = null

    @MainThread
    internal fun restore(store: AppStyleStore, level: GlassLevel) {
        this.store = store
        ceiling.value = level
        evaluation++
    }

    @MainThread
    internal fun preferenceChanged(store: AppStyleStore) {
        if (this.store === store) restore(store, GlassLevel.Liquid)
    }

    @MainThread
    fun lower(deviceLevel: GlassLevel = GlassLevel.Liquid) {
        val level = when (maxOf(deviceLevel, ceiling.value)) {
            GlassLevel.Liquid -> GlassLevel.Frosted
            GlassLevel.Frosted -> GlassLevel.Solid
            GlassLevel.Solid -> return
        }
        store?.saveGlassCeiling(level)
        ceiling.value = level
    }
}

/**
 * The style of the root theme, for the legacy helpers ([PersonaTypography], [statusTone]) that are not composable.
 * Reading it inside composition still subscribes, so a style switch recomposes their callers.
 */
internal val ActiveStyle = mutableStateOf(AppStyle.Default)
