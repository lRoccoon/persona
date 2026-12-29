package persona.core.domain.navigation

import persona.core.contracts.api.SIDEBAR_GROUPS_MAX
import persona.core.contracts.api.SIDEBAR_GROUP_TITLE_MAX
import persona.core.contracts.api.SIDEBAR_PAGES_MAX
import persona.core.contracts.api.SidebarNavigationState
import persona.core.contracts.api.SidebarPageGroup
import persona.core.contracts.api.SidebarPrefs
import persona.core.contracts.api.canonicalSidebarPageKey
import persona.core.contracts.api.clampSidebarTitleCodePoints
import persona.core.contracts.api.isExtensionSidebarPage
import persona.core.contracts.api.isValidSidebarGroupId
import kotlin.random.Random

/**
 * Built-in pages that stay in the main sidebar list by default once enabled. Empty since #44362: all sidebar pages
 * (built-in including `settings`, and extension `p:*`) default to hidden until explicitly enabled via `sidebar_enabled`
 * (matching `TOP_PAGES` in `web/src/lib/sidebar-pages.ts`).
 */
val SIDEBAR_TOP_PAGES: Set<String> = emptySet()

// Frozen Android inventory from before visibility v2. Future pages must still opt in.
private val legacyMain = setOf("home", "inbox", "tasks", "todos")
private val legacyPages = legacyMain + setOf(
    "routines", "kb", "health", "terminal", "starred", "messages", "machines", "workspace-board", "settings",
)

/** Render-only inputs shared by the drawer and organizer. Edits always use the original stored prefs. */
data class SidebarDisplay(
    val prefs: SidebarPrefs,
    val enabled: List<String>,
    val omitted: List<String>,
    val legacySidebar: Boolean = false,
)

fun SidebarNavigationState.sidebarDisplay(): SidebarDisplay {
    if (!legacySidebar) return SidebarDisplay(prefs, sidebarEnabled, sidebarOmitted, legacySidebar = false)
    val enabled = (legacyPages + sidebarEnabled).toMutableSet()
    if (!prefs.needsSidebarOptIn("published")) enabled.add("published")
    enabled.removeAll(locallyHidden.toSet())
    val omitted = (sidebarOmitted + locallyHidden.filter(::isExtensionSidebarPage)).distinct()
    // An explicit More placement wins. Assignment and ordering stay with the original groups.
    val shown = prefs.shown + legacyMain.filterNot { it in prefs.hidden || it in prefs.shown }
    return SidebarDisplay(prefs.copy(shown = shown), enabled.toList(), omitted, legacySidebar = true)
}

/** Canonical key for the Settings sidebar page (`"settings"` in `/api/v1/navigation`). */
const val SIDEBAR_SETTINGS_PAGE = "settings"

/**
 * How many grouped extension pages stay in the main sidebar list by default before later ones wait under More
 * (matching `EXTENSION_CAP` in `web/src/lib/sidebar-pages.ts`).
 */
const val SIDEBAR_EXTENSION_CAP = 3

/**
 * Returns [keys] in the user's [order]. Any key absent from [order] (a newly added page or extension) is inserted
 * immediately before the first subsequent default key already present in [order], so new extensions land before
 * Settings as they would by default (`ordered` in `web/src/lib/sidebar-pages.ts`).
 */
fun orderedSidebarPages(keys: List<String>, order: List<String>): List<String> {
    val present = keys.toSet()
    val out = mutableListOf<String>()
    val seenOrder = LinkedHashSet<String>()
    for (k in order) {
        if (k in present && seenOrder.add(k)) out.add(k)
    }
    val known = out.toSet()
    keys.forEachIndexed { index, key ->
        if (key in known) return@forEachIndexed
        val next = keys.subList(index + 1, keys.size).firstOrNull { it in known }
        val targetIndex = if (next == null) out.size else out.indexOf(next)
        out.add(targetIndex, key)
    }
    return out
}

/**
 * Single source of truth for whether each page stays in the sidebar list rather than waiting under More
 * (matching `inList` in `web/src/lib/sidebar-pages.ts`):
 * - Explicit `hidden` always folds the page under More.
 * - Explicit `shown` or assignment to a valid active group (`prefs.assign[k]` in active group ids) keeps it in the list.
 * - Everyday built-in pages in [SIDEBAR_TOP_PAGES] (`home`, `inbox`, `todos`) stay in the list by default.
 * - Extension pages whose manifest declares an active (non-removed) group stay in that group while fewer than
 *   [SIDEBAR_EXTENSION_CAP] extension pages are in the list (counted in the order of [pages]).
 * - Every other page (other built-in pages, Settings, and ungrouped extension pages) waits under More by default.
 */
fun <T> inSidebarList(
    pages: List<T>,
    prefs: SidebarPrefs,
    keyOf: (T) -> String,
    groupOf: (T) -> SidebarPageGroup?,
    topOf: (T) -> Boolean = { false },
): Set<String> {
    val validGroupIds = sidebarPageGroups(pages, prefs, groupOf).mapTo(LinkedHashSet()) { it.id }
    val shown = prefs.shown.toSet()
    val hidden = prefs.hidden.toSet()
    fun placed(key: String): Boolean {
        val moved = prefs.assign[key]
        return moved != null && moved in validGroupIds
    }
    var extensions = pages.count { page ->
        val key = keyOf(page)
        isExtensionSidebarPage(key) && key !in hidden && (key in shown || placed(key))
    }
    val out = LinkedHashSet<String>()
    for (page in pages) {
        val key = keyOf(page)
        if (key in hidden) continue
        if (key in shown || placed(key) || key in SIDEBAR_TOP_PAGES || topOf(page)) {
            out.add(key)
        } else {
            val declaredGroupId = groupOf(page)?.id
            if (
                isExtensionSidebarPage(key) &&
                !declaredGroupId.isNullOrEmpty() &&
                declaredGroupId in validGroupIds &&
                extensions < SIDEBAR_EXTENSION_CAP
            ) {
                out.add(key)
                extensions++
            }
        }
    }
    return out
}

/** Convenience overload for bare page keys (no declared extension groups), matching `inList(string[], prefs)`. */
fun inSidebarList(keys: List<String>, prefs: SidebarPrefs): Set<String> =
    inSidebarList(keys, prefs, keyOf = { it }, groupOf = { null })

/** Reordering saves every key. Only an explicit main list, More or group choice enables Published pages. */
fun SidebarPrefs.needsSidebarOptIn(key: String): Boolean =
    key == "published" && key !in shown && key !in hidden && key !in assign

fun SidebarPrefs.sidebarOmissions(sidebarOmitted: List<String>): List<String> =
    if (needsSidebarOptIn("published") && "published" !in sidebarOmitted) sidebarOmitted + "published"
    else sidebarOmitted

/**
 * Whether a sidebar page is visible in the sidebar / More list given `sidebar_enabled` (opt-in sidebar pages) and
 * `sidebar_omitted` (omitted pages). Under `navigation_sidebar_visibility_v2` ([legacySidebar] == false), all sidebar
 * pages (built-in including `settings`, and extension `p:*`) stay hidden by default on both fresh and upgraded accounts
 * unless explicitly listed in [sidebarEnabled] and not listed in [sidebarOmitted]. On pre-v2 hubs ([legacySidebar] ==
 * true), extension pages remain visible unless omitted (`isSidebarPageVisible` in `web/src/lib/sidebar-eligibility.ts`).
 */
/** Extension page key written by Web and iOS for the merged Health entry; Android renders native `health`. */
const val HEALTH_EXTENSION_PAGE_KEY = "p:health/home"

fun isSidebarPageVisible(
    key: String,
    sidebarEnabled: Set<String>,
    sidebarOmitted: Set<String> = emptySet(),
    legacySidebar: Boolean = false,
): Boolean {
    val canonical = canonicalSidebarPageKey(key)
    if (canonical in sidebarOmitted) return false
    if (canonical == "health" && HEALTH_EXTENSION_PAGE_KEY in sidebarOmitted) return false
    if (legacySidebar && isExtensionSidebarPage(canonical)) return true
    if (canonical == "health" && HEALTH_EXTENSION_PAGE_KEY in sidebarEnabled) return true
    return canonical in sidebarEnabled
}

/** Split of pages into the main sidebar list and what waits under More, both in user order. */
data class ArrangedSidebarPages<T>(
    val shown: List<T>,
    val more: List<T>,
)

fun <T> arrangeSidebarPages(
    pages: List<T>,
    prefs: SidebarPrefs,
    keyOf: (T) -> String,
    groupOf: (T) -> SidebarPageGroup? = { null },
    topOf: (T) -> Boolean = { false },
    sidebarOmitted: List<String> = emptyList(),
    sidebarEnabled: List<String> = emptyList(),
    legacySidebar: Boolean = false,
): ArrangedSidebarPages<T> {
    val byKey = LinkedHashMap<String, T>(pages.size)
    val defaultKeys = ArrayList<String>(pages.size)
    for (page in pages) {
        val key = keyOf(page)
        if (byKey.putIfAbsent(key, page) == null) defaultKeys.add(key)
    }
    val orderedPages = orderedSidebarPages(defaultKeys, prefs.order).mapNotNull { byKey[it] }
    val listed = inSidebarList(orderedPages, prefs, keyOf, groupOf, topOf)
    val omitted = sidebarOmitted.mapTo(mutableSetOf(), ::canonicalSidebarPageKey)
    val enabled = sidebarEnabled.mapTo(mutableSetOf(), ::canonicalSidebarPageKey)
    val shown = ArrayList<T>(orderedPages.size)
    val more = ArrayList<T>()
    for (page in orderedPages) {
        val key = keyOf(page)
        if (!isSidebarPageVisible(key, enabled, omitted, legacySidebar = legacySidebar)) continue
        if (key in listed) shown.add(page) else more.add(page)
    }
    return ArrangedSidebarPages(shown = shown, more = more)
}

/**
 * Computes the sidebar groups in display order (`pageGroups` in `web/src/lib/sidebar-pages.ts`):
 * - `""` (built-in Pages) is always present;
 * - User groups (`u:*`) survive even when empty until removed;
 * - Extension-declared groups appear when at least one current page declares them and they are not in `removed`;
 * - Saved `prefs.groups` controls order and optional renamed titles; newly discovered groups append at the end.
 */
fun <T> sidebarPageGroups(
    pages: List<T>,
    prefs: SidebarPrefs,
    groupOf: (T) -> SidebarPageGroup?,
): List<SidebarPageGroup> {
    val declared = LinkedHashMap<String, String>()
    for (page in pages) {
        val g = groupOf(page) ?: continue
        if (g.id.isNotEmpty() && g.id !in declared) {
            declared[g.id] = g.title.orEmpty()
        }
    }
    val removed = prefs.removed.toSet()
    val out = mutableListOf<SidebarPageGroup>()
    val seen = LinkedHashSet<String>()

    fun addGroup(id: String, title: String?) {
        if (!seen.add(id)) return
        if (id.isNotEmpty() && !id.startsWith("u:") && (id in removed || id !in declared)) return
        if (id.startsWith("u:") && title.isNullOrEmpty()) return
        out.add(SidebarPageGroup(id, title?.takeIf { it.isNotEmpty() }))
    }

    if (prefs.groups.none { it.id == "" }) addGroup("", null)
    for (g in prefs.groups) {
        addGroup(g.id, g.title ?: declared[g.id])
    }
    for ((id, title) in declared) {
        addGroup(id, title)
    }
    return out
}

/** Resolves which group id owns a page (`groupOf` in `web/src/lib/sidebar-pages.ts`). */
fun sidebarGroupForPage(
    key: String,
    declaredGroupId: String?,
    prefs: SidebarPrefs,
    validGroupIds: Set<String>,
): String {
    val assigned = prefs.assign[key]
    if (assigned != null && assigned in validGroupIds) return assigned
    return if (!declaredGroupId.isNullOrEmpty() && declaredGroupId in validGroupIds) declaredGroupId else ""
}

/** One rendered group section in the sidebar or organizer. */
data class SidebarPageSection<T>(
    val id: String,
    val title: String?,
    val pages: List<T>,
)

/** Full sidebar arrangement: grouped visible sections plus folded More pages. */
data class ArrangedSidebarSections<T>(
    val sections: List<SidebarPageSection<T>>,
    val more: List<T>,
)

fun <T> arrangeSidebarSections(
    pages: List<T>,
    prefs: SidebarPrefs,
    keyOf: (T) -> String,
    groupOf: (T) -> SidebarPageGroup?,
    topOf: (T) -> Boolean = { false },
    sidebarOmitted: List<String> = emptyList(),
    sidebarEnabled: List<String> = emptyList(),
    legacySidebar: Boolean = false,
): ArrangedSidebarSections<T> {
    val arranged = arrangeSidebarPages(pages, prefs, keyOf, groupOf, topOf, sidebarOmitted, sidebarEnabled, legacySidebar)
    val groups = sidebarPageGroups(pages, prefs, groupOf)
    val validIds = groups.mapTo(LinkedHashSet()) { it.id }
    val buckets = LinkedHashMap<String, MutableList<T>>(groups.size).apply {
        groups.forEach { put(it.id, mutableListOf()) }
    }
    for (page in arranged.shown) {
        val groupId = sidebarGroupForPage(keyOf(page), groupOf(page)?.id, prefs, validIds)
        buckets.getOrPut(groupId) { mutableListOf() }.add(page)
    }
    val sections = groups.map { group ->
        SidebarPageSection(
            id = group.id,
            title = group.title,
            pages = buckets[group.id].orEmpty(),
        )
    }
    return ArrangedSidebarSections(sections = sections, more = arranged.more)
}

/** Generates a valid user group id matching `u:[a-z0-9]{1,16}` (`server/internal/assistant/navigation.go`). */
fun generateSidebarUserGroupId(
    timeMillis: Long = System.currentTimeMillis(),
    randomSeed: Int = Random.nextInt(1296),
): String {
    val ts = (timeMillis.coerceAtLeast(0L)).toString(36).takeLast(12)
    val suffix = (randomSeed and 0x7fffffff).toString(36).padStart(2, '0').takeLast(2)
    return "u:$ts$suffix"
}

/** Moves [key] between main list (`shown = true`) and More (`shown = false`); the choice sticks over defaults. */
fun SidebarPrefs.withSidebarPageShown(key: String, shown: Boolean): SidebarPrefs = copy(
    shown = if (shown) this.shown.filterNot { it == key } + key else this.shown.filterNot { it == key },
    hidden = if (shown) hidden.filterNot { it == key } else hidden.filterNot { it == key } + key,
)

/** Shows a newly turned-on optional page unless the user already placed it (`showTurnedOnPage` in Web). */
fun SidebarPrefs.withTurnedOnSidebarPage(key: String): SidebarPrefs =
    if (key in shown || key in hidden || key in assign) this else withSidebarPageShown(key, true)

/** Writes the available pages in their new order while keeping saved slots for unavailable pages. */
fun SidebarPrefs.withSidebarPageOrder(keys: List<String>): SidebarPrefs {
    val available = keys.distinct()
    val availableKeys = available.toSet()
    val reordered = available.iterator()
    var remainingUnavailableSlots = SIDEBAR_PAGES_MAX - available.size
    val nextOrder = buildList {
        for (key in order) {
            if (key in availableKeys) {
                add(reordered.next())
            } else if (remainingUnavailableSlots > 0) {
                add(key)
                remainingUnavailableSlots--
            }
        }
        addAll(reordered.asSequence())
    }
    return copy(order = nextOrder)
}

/** Moves [key] by [delta] (-1 up, +1 down) within [keys]. */
fun SidebarPrefs.withSidebarPageMoved(keys: List<String>, key: String, delta: Int): SidebarPrefs {
    val i = keys.indexOf(key)
    val j = i + delta
    if (i < 0 || j !in keys.indices) return this
    val next = keys.toMutableList()
    next[i] = next[j].also { next[j] = next[i] }
    return withSidebarPageOrder(next)
}

/** Swaps [key] with its adjacent sibling in [groupKeys], updating the full [allKeys] order (matching Web). */
fun SidebarPrefs.withSidebarPageMovedInGroup(
    allKeys: List<String>,
    groupKeys: List<String>,
    key: String,
    delta: Int,
): SidebarPrefs {
    val pos = groupKeys.indexOf(key)
    val other = groupKeys.getOrNull(pos + delta) ?: return this
    val i = allKeys.indexOf(key)
    val j = allKeys.indexOf(other)
    if (i < 0 || j < 0) return this
    val next = allKeys.toMutableList()
    next[i] = next[j].also { next[j] = next[i] }
    return withSidebarPageOrder(next)
}

private fun SidebarPrefs.listedGroups(currentGroupIds: List<String>): List<SidebarPageGroup> =
    currentGroupIds.map { id -> groups.firstOrNull { it.id == id } ?: SidebarPageGroup(id) }

/** Creates a user-owned group at the end of [currentGroupIds]; returns null if title is blank or cap reached. */
fun SidebarPrefs.withSidebarGroupAdded(
    currentGroupIds: List<String>,
    title: String,
    idGenerator: () -> String = ::generateSidebarUserGroupId,
): Pair<SidebarPrefs, String>? {
    val trimmed = clampSidebarTitleCodePoints(title.trim(), SIDEBAR_GROUP_TITLE_MAX)
    if (trimmed.isEmpty()) return null
    val existing = listedGroups(currentGroupIds)
    if (existing.size >= SIDEBAR_GROUPS_MAX) return null
    var id = idGenerator()
    var attempts = 0
    while (existing.any { it.id == id } && attempts < 8) {
        id = generateSidebarUserGroupId(System.currentTimeMillis() + attempts + 1, Random.nextInt(1296))
        attempts++
    }
    if (!isValidSidebarGroupId(id) || !id.startsWith("u:")) return null
    return copy(groups = existing + SidebarPageGroup(id, trimmed)) to id
}

/** Renames group [groupId] (blank restores default name for non-user groups; user groups require a name). */
fun SidebarPrefs.withSidebarGroupRenamed(
    currentGroupIds: List<String>,
    groupId: String,
    title: String,
): SidebarPrefs {
    val trimmed = clampSidebarTitleCodePoints(title.trim(), SIDEBAR_GROUP_TITLE_MAX)
    if (groupId.startsWith("u:") && trimmed.isEmpty()) return this
    val updated = listedGroups(currentGroupIds).map { g ->
        if (g.id == groupId) g.copy(title = trimmed.takeIf { it.isNotEmpty() }) else g
    }
    return copy(groups = updated)
}

/** Moves group [groupId] by [delta] (-1 up, +1 down). */
fun SidebarPrefs.withSidebarGroupMoved(
    currentGroupIds: List<String>,
    groupId: String,
    delta: Int,
): SidebarPrefs {
    val list = listedGroups(currentGroupIds).toMutableList()
    val i = list.indexOfFirst { it.id == groupId }
    val j = i + delta
    if (i < 0 || j !in list.indices) return this
    list[i] = list[j].also { list[j] = list[i] }
    return copy(groups = list)
}

/** Removes group [groupId] (built-in `""` cannot be removed); extension groups are recorded in `removed`. */
fun SidebarPrefs.withSidebarGroupRemoved(groupId: String): SidebarPrefs {
    if (groupId.isEmpty()) return this
    val nextAssign = assign.filterValues { it != groupId }
    val nextGroups = groups.filterNot { it.id == groupId }
    val nextRemoved = if (groupId.startsWith("u:")) removed else removed.filterNot { it == groupId } + groupId
    return copy(groups = nextGroups, assign = nextAssign, removed = nextRemoved)
}

/** Removes any explicit group assignment for [key], returning it to its default group (`clearPageGroup` in Web). */
fun SidebarPrefs.withSidebarPageGroupCleared(key: String): SidebarPrefs =
    if (key !in assign) this else copy(assign = assign - key)

/**
 * Assigns page [key] to [groupId] (`""` for Pages) and clears any explicit hide so the moved page appears there
 * (matching `setPageGroup` in `web/src/lib/sidebar-pages.ts`).
 */
fun SidebarPrefs.withSidebarPageGroup(key: String, groupId: String): SidebarPrefs = copy(
    hidden = hidden.filterNot { it == key },
    assign = assign + (key to groupId),
)
