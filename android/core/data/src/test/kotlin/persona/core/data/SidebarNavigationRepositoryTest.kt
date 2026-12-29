package persona.core.data

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import persona.core.contracts.Hello
import persona.core.contracts.NavigationEvent
import persona.core.contracts.ServerEvent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.NavigationFetchResult
import persona.core.contracts.api.NavigationPreferencesApi
import persona.core.contracts.api.NavigationSaveResult
import persona.core.contracts.api.NavigationSyncStatus
import persona.core.contracts.api.NavigationWire
import persona.core.contracts.api.SidebarPageGroup
import persona.core.contracts.api.SidebarPrefs
import persona.core.contracts.api.SocketHello
import persona.core.domain.navigation.isSidebarPageVisible
import persona.core.domain.navigation.sidebarDisplay
import java.io.IOException

class SidebarNavigationRepositoryTest {
    @get:Rule val temporary = TemporaryFolder()

    private class FakeConnection : HubConnection {
        override val currentHello = MutableStateFlow<SocketHello?>(null)
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 16)
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = false
    }

    private class FakeNavigationApi(
        var fetch: suspend () -> NavigationFetchResult = { NavigationFetchResult.Loaded(null) },
        var save: suspend (SidebarPrefs) -> NavigationSaveResult = { NavigationSaveResult.Saved(it) },
    ) : NavigationPreferencesApi {
        val puts = mutableListOf<SidebarPrefs>()
        val patches = mutableListOf<Pair<String, Boolean>>()
        val enabledPatches = mutableListOf<Pair<String, Boolean>>()
        val visibilityPuts = mutableListOf<Pair<List<String>?, List<String>?>>()
        var patch: suspend () -> NavigationSaveResult = { error("Unexpected visibility change") }
        var enabledPatch: suspend () -> NavigationSaveResult = { error("Unexpected enabled change") }
        var visibilityPut: suspend (List<String>?, List<String>?) -> NavigationSaveResult = { enabled, omitted ->
            NavigationSaveResult.Saved(null, omitted, enabled)
        }
        override suspend fun patchSidebarVisibility(page: String, omitted: Boolean): NavigationSaveResult {
            patches += page to omitted
            return patch()
        }
        override suspend fun patchSidebarEnabled(page: String, enabled: Boolean): NavigationSaveResult {
            enabledPatches += page to enabled
            return enabledPatch()
        }
        override suspend fun putSidebarVisibility(
            sidebarEnabled: List<String>?,
            sidebarOmitted: List<String>?,
        ): NavigationSaveResult {
            visibilityPuts += sidebarEnabled to sidebarOmitted
            return visibilityPut(sidebarEnabled, sidebarOmitted)
        }
        var reads = 0
        override suspend fun readNavigation(): NavigationFetchResult {
            reads++
            return fetch()
        }
        override suspend fun putSidebarPages(pages: SidebarPrefs): NavigationSaveResult {
            puts += pages
            return save(pages)
        }
    }

    private fun withScope(block: suspend (CoroutineScope) -> Unit) = runBlocking {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        try {
            block(scope)
        } finally {
            scope.cancel()
        }
    }

    @Test fun v1VisibilitySurvivesReconnectAndLocalHidesDoNotEraseSharedLayout() = withScope { scope ->
        val cache = ListSnapshotStore(temporary.newFolder())
        val prefs = SidebarPrefs(shown = listOf("messages"), hidden = listOf("inbox"))
        val api = FakeNavigationApi(fetch = { NavigationFetchResult.Loaded(prefs, listOf("kb")) })
        val v1 = Hello(features = listOf("navigation_sidebar_visibility_v1"))
        val connection = FakeConnection().apply { currentHello.value = SocketHello(1, v1) }
        val repo = SidebarNavigationRepository(api, connection, scope, cache)
        val initial = withTimeout(5000) { repo.state.first { it.legacySidebar && it.syncStatus == NavigationSyncStatus.Synced } }
        assertEquals(prefs, initial.prefs)
        assertTrue(initial.sidebarEnabled.isEmpty())
        val initialDisplay = initial.sidebarDisplay()
        assertTrue(initialDisplay.legacySidebar)
        assertTrue("home" in initialDisplay.enabled)
        assertTrue(isSidebarPageVisible("p:markets/watchlist", initialDisplay.enabled.toSet(), initialDisplay.omitted.toSet(), legacySidebar = initialDisplay.legacySidebar))
        assertTrue(repo.setEnabled("home", false))
        assertFalse("home" in repo.state.value.sidebarDisplay().enabled)
        connection.currentHello.value = null
        val offline = withTimeout(5000) { repo.state.first { !it.canEditVisibility } }
        assertTrue(offline.legacySidebar)
        assertFalse("home" in offline.sidebarDisplay().enabled)
        val reopened = FakeConnection().apply { currentHello.value = SocketHello(2, v1) }
        val restarted = SidebarNavigationRepository(api, reopened, scope, cache)
        val restored = withTimeout(5000) { restarted.state.first { it.legacySidebar && it.syncStatus == NavigationSyncStatus.Synced } }
        assertFalse("home" in restored.sidebarDisplay().enabled)
        assertTrue(restarted.setEnabled("home", true))
        assertTrue("home" in restarted.state.value.sidebarDisplay().enabled)
        assertTrue(restarted.setEnabled("inbox", false))
        assertTrue(restarted.resetVisibility())
        assertTrue("inbox" in restarted.state.value.sidebarDisplay().enabled)
        assertEquals(prefs, restarted.state.value.prefs)
        assertTrue(api.puts.isEmpty())
        assertTrue(api.enabledPatches.isEmpty())
    }

    @Test fun v2OptInSurvivesReadOnlyHelloAndV1OnlyRemainsReadable() = withScope { scope ->
        val v1 = Hello(features = listOf("navigation_sidebar_visibility_v1"), readOnly = true)
        val v2 = v1.copy(features = v1.features + "navigation_sidebar_visibility_v2")
        val connection = FakeConnection()
        val api = FakeNavigationApi(fetch = { NavigationFetchResult.Loaded(SidebarPrefs.Empty) })
        val repo = SidebarNavigationRepository(api, connection, scope)
        assertTrue(repo.state.value.sidebarDisplay().enabled.isEmpty())
        connection.currentHello.value = SocketHello(1, v1)
        val old = withTimeout(5000) { repo.state.first { it.legacySidebar } }
        assertTrue("home" in old.sidebarDisplay().enabled)
        assertFalse(repo.setEnabled("home", false))
        connection.currentHello.value = SocketHello(2, v2)
        val next = withTimeout(5000) { repo.state.first { !it.legacySidebar } }
        val nextDisplay = next.sidebarDisplay()
        assertFalse(nextDisplay.legacySidebar)
        assertTrue(nextDisplay.enabled.isEmpty())
        assertFalse(isSidebarPageVisible("p:markets/watchlist", nextDisplay.enabled.toSet(), nextDisplay.omitted.toSet(), legacySidebar = nextDisplay.legacySidebar))
        api.fetch = { NavigationFetchResult.Loaded(SidebarPrefs.Empty, emptyList(), listOf("kb")) }
        repo.refresh()
        assertEquals(listOf("kb"), repo.state.value.sidebarDisplay().enabled)
        assertFalse(repo.setEnabled("home", true))
    }

    @Test fun maskOnlyFetchPushAndClearSurvivePageEditsResetAndRestart() = withScope { scope ->
        val disk = ListSnapshotStore(temporary.newFolder())
        val conn = FakeConnection()
        val api = FakeNavigationApi(fetch = { NavigationFetchResult.Loaded(null, listOf("inbox"), listOf("kb", "settings")) })
        val repo = SidebarNavigationRepository(api, conn, scope, disk)
        withTimeout(5000) { repo.state.first { it.syncStatus == NavigationSyncStatus.Synced } }
        assertEquals(listOf("inbox"), repo.state.value.sidebarOmitted)
        assertEquals(listOf("kb", "settings"), repo.state.value.sidebarEnabled)
        assertTrue(api.puts.isEmpty())
        withTimeout(5000) { conn.events.subscriptionCount.first { it > 0 } }
        val pages = SidebarPrefs.parse("""{"shown":["inbox"],"future":true}""")
        conn.events.emit(NavigationEvent(pages = pages))
        withTimeout(5000) { repo.state.first { it.prefs == pages } }
        assertEquals(listOf("inbox"), repo.state.value.sidebarOmitted)
        assertEquals(listOf("kb", "settings"), repo.state.value.sidebarEnabled)
        assertTrue(repo.reset())
        assertEquals(SidebarPrefs.parse("""{"future":true}"""), api.puts.single())
        assertEquals(listOf("inbox"), repo.state.value.sidebarOmitted)
        assertEquals(listOf("kb", "settings"), repo.state.value.sidebarEnabled)
        val edited = pages.copy(hidden = listOf("kb"))
        assertTrue(repo.update(edited))
        conn.events.emit(NavigationEvent(NavigationWire.decode("""{"sidebar_omitted":["settings","kb"],"sidebar_enabled":["home","settings"]}""")))
        withTimeout(5000) { repo.state.first { it.sidebarOmitted == listOf("settings", "kb") && it.sidebarEnabled == listOf("home", "settings") } }
        val offline = SidebarNavigationRepository(null, null, scope, disk)
        offline.refresh()
        assertEquals(edited, offline.state.value.prefs)
        assertEquals(listOf("settings", "kb"), offline.state.value.sidebarOmitted)
        assertEquals(listOf("home", "settings"), offline.state.value.sidebarEnabled)
        conn.events.emit(NavigationEvent(NavigationWire.decode("""{"sidebar_omitted":[],"sidebar_enabled":[]}""")))
        withTimeout(5000) { repo.state.first { it.sidebarOmitted.isEmpty() && it.sidebarEnabled.isEmpty() } }
        assertEquals(edited, repo.state.value.prefs)
    }

    @Test fun visibilityRequiresTheCurrentWritableHelloAndOnlyPersistsTheConfirmedMask() = withScope { scope ->
        val disk = ListSnapshotStore(temporary.newFolder())
        val pages = SidebarPrefs(hidden = listOf("kb"), order = listOf("kb", "inbox"))
        val api = FakeNavigationApi(fetch = { NavigationFetchResult.Loaded(pages, listOf("kb")) })
        val connection = FakeConnection()
        val repo = SidebarNavigationRepository(api, connection, scope, disk)
        withTimeout(5000) { repo.state.first { it.syncStatus == NavigationSyncStatus.Synced } }
        val hello = Hello(features = listOf("navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"))
        connection.currentHello.value = SocketHello(1, Hello())
        assertFalse(repo.setOmitted("kb", false))
        connection.currentHello.value = SocketHello(2, hello.copy(readOnly = true))
        assertFalse(repo.setOmitted("kb", false))
        assertFalse(repo.setEnabled("settings", true))
        connection.currentHello.value = SocketHello(3, hello)
        withTimeout(5000) { repo.state.first { it.canEditVisibility && it.canEditEnabled } }
        api.patch = { NavigationSaveResult.Saved(null, listOf("settings")) }
        assertTrue(repo.setOmitted("settings", true))
        assertEquals(listOf("settings" to true), api.patches)
        assertEquals(listOf("settings"), repo.state.value.sidebarOmitted)
        api.patch = { NavigationSaveResult.Saved(null, listOf("inbox")) }
        assertTrue(repo.setOmitted("knowledge", false))
        assertEquals(listOf("settings" to true, "kb" to false), api.patches)
        assertEquals(listOf("inbox"), repo.state.value.sidebarOmitted)
        assertEquals(pages, repo.state.value.prefs)
        api.enabledPatch = { NavigationSaveResult.Saved(null, null, listOf("kb", "settings")) }
        assertTrue(repo.setEnabled("knowledge", true))
        assertEquals(listOf("kb" to true), api.enabledPatches)
        assertEquals(listOf("kb", "settings"), repo.state.value.sidebarEnabled)
        assertTrue(repo.resetVisibility())
        assertEquals(listOf(emptyList<String>() to emptyList<String>()), api.visibilityPuts)
        assertTrue(repo.state.value.sidebarEnabled.isEmpty())
        assertTrue(repo.state.value.sidebarOmitted.isEmpty())
        api.patch = { throw IOException() }
        assertFalse(repo.setOmitted("kb", true))
        assertEquals(NavigationSyncStatus.Synced, repo.state.value.syncStatus)
        val offline = SidebarNavigationRepository(null, null, scope, disk)
        offline.refresh()
        assertEquals(pages, offline.state.value.prefs)
        assertTrue(offline.state.value.sidebarOmitted.isEmpty())
        assertTrue(offline.state.value.sidebarEnabled.isEmpty())
        assertFalse(offline.state.value.canEditVisibility)
        // Offline/local fallback still allows opting built-in pages in locally.
        assertTrue(offline.setEnabled("settings", true))
        assertEquals(listOf("settings"), offline.state.value.sidebarEnabled)
        connection.currentHello.value = null
        assertFalse(repo.setOmitted("inbox", false))
        withTimeout(5000) { repo.state.first { !it.canEditVisibility && !it.canEditEnabled } }
        assertTrue(api.puts.isEmpty())
    }

    @Test fun rejectedVisibilityWritesRemoveTheControlWithoutFallingBackToPages() = withScope { scope ->
        for (failure in listOf(NavigationSaveResult.ReadOnly, NavigationSaveResult.Unsupported)) {
            val connection = FakeConnection()
            connection.currentHello.value = SocketHello(1, Hello(features = listOf("navigation_sidebar_visibility_v1")))
            val api = FakeNavigationApi().apply { patch = { failure } }
            val repo = SidebarNavigationRepository(api, connection, scope)
            withTimeout(5000) { repo.state.first { it.canEditVisibility && it.syncStatus == NavigationSyncStatus.Synced } }
            assertFalse(repo.setOmitted("inbox", true))
            assertFalse(repo.state.value.canEditVisibility)
            assertFalse(repo.setOmitted("inbox", true))
            assertEquals(listOf("inbox" to true), api.patches)
            assertTrue(api.puts.isEmpty())
        }
    }

    @Test fun restoresCachedPrefsOnStartupAndSyncsFromHubAndWebSocketPush() = withScope { scope ->
        val disk = ListSnapshotStore(temporary.newFolder())
        val initial = SidebarPrefs(order = listOf("todos", "inbox"), hidden = listOf("kb"))
        val conn1 = FakeConnection()
        val api1 = FakeNavigationApi(
            fetch = { NavigationFetchResult.Unsupported },
            save = { NavigationSaveResult.Unsupported },
        )
        val repo1 = SidebarNavigationRepository(api1, conn1, scope, disk)
        repo1.refresh()
        assertTrue(repo1.update(initial))
        assertEquals(NavigationSyncStatus.LocalOnly, repo1.state.value.syncStatus)

        // Second session restores local cache immediately, then upgrades to hub record on refresh.
        val remote = SidebarPrefs(
            order = listOf("inbox", "todos"),
            hidden = listOf("routines"),
            groups = listOf(SidebarPageGroup("u:work", "Work"), SidebarPageGroup("")),
            assign = mapOf("inbox" to "u:work"),
        )
        val conn2 = FakeConnection()
        val api2 = FakeNavigationApi(fetch = { NavigationFetchResult.Loaded(remote) })
        val repo2 = SidebarNavigationRepository(api2, conn2, scope, disk)
        repo2.refresh()
        assertEquals(remote, repo2.state.value.prefs)
        assertEquals(NavigationSyncStatus.Synced, repo2.state.value.syncStatus)

        // Live WebSocket navigation event updates state immediately without extra GET.
        withTimeout(5000) { conn2.events.subscriptionCount.first { it > 0 } }
        val pushed = SidebarPrefs(hidden = listOf("health"))
        val readsBeforePush = api2.reads
        conn2.events.emit(NavigationEvent(pages = pushed))
        withTimeout(5000) { repo2.state.first { it.prefs == pushed } }
        assertEquals(pushed, repo2.state.value.prefs)
        assertEquals(readsBeforePush, api2.reads)
    }

    @Test fun handsOverLocalPrefsWhenHubHasNoRecordYet() = withScope { scope ->
        val disk = ListSnapshotStore(temporary.newFolder())
        val local = SidebarPrefs(hidden = listOf("routines"))
        val localRepo = SidebarNavigationRepository(null, null, scope, disk)
        assertTrue(localRepo.update(local))

        val conn = FakeConnection()
        val api = FakeNavigationApi(fetch = { NavigationFetchResult.Loaded(null) })
        val syncedRepo = SidebarNavigationRepository(api, conn, scope, disk)
        syncedRepo.refresh()
        assertTrue(api.puts.isNotEmpty())
        assertEquals(local, api.puts.first())
        assertEquals(local, syncedRepo.state.value.prefs)
        assertEquals(NavigationSyncStatus.Synced, syncedRepo.state.value.syncStatus)
    }

    @Test fun readOnly403HandoverPreservesCachedLocalPrefsInMemoryAndOnDisk() = withScope { scope ->
        val disk = ListSnapshotStore(temporary.newFolder())
        val cachedLocal = SidebarPrefs(
            order = listOf("todos", "inbox"),
            hidden = listOf("routines"),
            groups = listOf(SidebarPageGroup("u:daily", "Daily"), SidebarPageGroup("")),
            assign = mapOf("todos" to "u:daily"),
        )

        // 1. Older hub without /api/v1/navigation: device caches chosen arrangement locally.
        val oldHubApi = FakeNavigationApi(
            fetch = { NavigationFetchResult.Unsupported },
            save = { NavigationSaveResult.Unsupported },
        )
        val oldRepo = SidebarNavigationRepository(oldHubApi, FakeConnection(), scope, disk)
        oldRepo.refresh()
        assertTrue(oldRepo.update(cachedLocal))
        assertEquals(NavigationSyncStatus.LocalOnly, oldRepo.state.value.syncStatus)

        // 2. Hub upgrades with no stored record yet (remotePages == null), while this device is read-only (403).
        val upgradedConn = FakeConnection()
        val upgradedApi = FakeNavigationApi(
            fetch = { NavigationFetchResult.Loaded(null) },
            save = { NavigationSaveResult.ReadOnly },
        )
        val upgradedRepo = SidebarNavigationRepository(upgradedApi, upgradedConn, scope, disk)
        upgradedRepo.refresh()
        assertTrue(upgradedApi.puts.isNotEmpty())
        assertEquals(cachedLocal, upgradedRepo.state.value.prefs)
        assertEquals(NavigationSyncStatus.ReadOnly, upgradedRepo.state.value.syncStatus)

        // 3. Cold restart from disk must still restore cachedLocal (disk was not overwritten with Empty).
        val coldRestartRepo = SidebarNavigationRepository(null, null, scope, disk)
        coldRestartRepo.refresh()
        assertEquals(cachedLocal, coldRestartRepo.state.value.prefs)

        // 4. Once a full-access device writes to the hub, a live navigation push updates this read-only device.
        withTimeout(5000) { upgradedConn.events.subscriptionCount.first { it > 0 } }
        val remoteWritten = SidebarPrefs(hidden = listOf("kb"))
        upgradedConn.events.emit(NavigationEvent(pages = remoteWritten))
        withTimeout(5000) { upgradedRepo.state.first { it.prefs == remoteWritten } }
        assertEquals(remoteWritten, upgradedRepo.state.value.prefs)
        assertEquals(NavigationSyncStatus.ReadOnly, upgradedRepo.state.value.syncStatus)
    }

    @Test fun readOnly403RevertsOptimisticEditWhenHubHasAuthoritativeRecord() = withScope { scope ->
        val disk = ListSnapshotStore(temporary.newFolder())
        val authoritative = SidebarPrefs(hidden = listOf("routines"))
        val conn = FakeConnection()
        val api = FakeNavigationApi(
            fetch = { NavigationFetchResult.Loaded(authoritative) },
            save = { NavigationSaveResult.ReadOnly },
        )
        val repo = SidebarNavigationRepository(api, conn, scope, disk)
        repo.refresh()
        assertEquals(authoritative, repo.state.value.prefs)

        val ok = repo.update(SidebarPrefs(hidden = listOf("kb")))
        assertFalse(ok)
        assertEquals(authoritative, repo.state.value.prefs)
        assertEquals(NavigationSyncStatus.ReadOnly, repo.state.value.syncStatus)

        // Disk also reverted to the authoritative remote record.
        val restarted = SidebarNavigationRepository(null, null, scope, disk)
        restarted.refresh()
        assertEquals(authoritative, restarted.state.value.prefs)
    }

    @Test fun readOnlyStatusSticksAcrossLaterSuccessfulFetches() = withScope { scope ->
        // A 403 ReadOnly is the device's hub-granted role for the session. Once a write is refused with ReadOnly
        // (which reverts the optimistic edit to the authoritative record), a later successful GET — the init refresh
        // racing an explicit refresh, or a retry — must keep ReadOnly instead of overwriting it with Synced, while the
        // hub's newer pages still update the shown prefs. This is the state-machine interleaving that made
        // pendingUploadRejectedWith403RevertsWhenHubHasAuthoritativeRecord fail red on loaded CI.
        val authoritative = SidebarPrefs(hidden = listOf("routines"))
        val newer = SidebarPrefs(hidden = listOf("kb", "inbox"))
        val api = FakeNavigationApi(
            fetch = { NavigationFetchResult.Loaded(authoritative) },
            save = { NavigationSaveResult.ReadOnly },
        )
        val repo = SidebarNavigationRepository(api, FakeConnection(), scope, ListSnapshotStore(temporary.newFolder()))
        repo.refresh()
        assertEquals(authoritative, repo.state.value.prefs)
        assertEquals(NavigationSyncStatus.Synced, repo.state.value.syncStatus)

        // The device tries an edit; the hub refuses it 403 and the repo reverts to the authoritative record.
        assertFalse(repo.update(SidebarPrefs(hidden = listOf("kb"))))
        assertEquals(authoritative, repo.state.value.prefs)
        assertEquals(NavigationSyncStatus.ReadOnly, repo.state.value.syncStatus)

        // A subsequent plain successful fetch returns newer authoritative pages; the read-only role stays sticky.
        api.fetch = { NavigationFetchResult.Loaded(newer) }
        repo.refresh()
        assertEquals(newer, repo.state.value.prefs)
        assertEquals(NavigationSyncStatus.ReadOnly, repo.state.value.syncStatus)
    }

    @Test fun pendingUploadRejectedWith403RevertsWhenHubHasAuthoritativeRecord() = withScope { scope ->
        val disk = ListSnapshotStore(temporary.newFolder())
        val offlineApi = FakeNavigationApi(
            fetch = { throw IOException("offline") },
            save = { throw IOException("offline") },
        )
        val offlineEdit = SidebarPrefs(hidden = listOf("kb"))
        val repo1 = SidebarNavigationRepository(offlineApi, FakeConnection(), scope, disk)
        assertFalse(repo1.update(offlineEdit))
        assertEquals(NavigationSyncStatus.Error, repo1.state.value.syncStatus)

        // After restart, hub holds an authoritative record and refuses this read-only device with 403.
        val authoritative = SidebarPrefs(hidden = listOf("routines"))
        val readOnlyApi = FakeNavigationApi(
            fetch = { NavigationFetchResult.Loaded(authoritative) },
            save = { NavigationSaveResult.ReadOnly },
        )
        val repo2 = SidebarNavigationRepository(readOnlyApi, FakeConnection(), scope, disk)
        repo2.refresh()
        assertEquals(authoritative, repo2.state.value.prefs)
        assertEquals(NavigationSyncStatus.ReadOnly, repo2.state.value.syncStatus)
    }

    @Test fun failedWriteKeepsLocalEditAndRetriesOnReconnectHello() = withScope { scope ->
        val disk = ListSnapshotStore(temporary.newFolder())
        val conn = FakeConnection()
        var failWrite = true
        val api = FakeNavigationApi(
            fetch = { NavigationFetchResult.Loaded(SidebarPrefs.Empty) },
            save = { pages ->
                if (failWrite) throw IOException("offline")
                NavigationSaveResult.Saved(pages)
            },
        )
        val repo = SidebarNavigationRepository(api, conn, scope, disk)
        repo.refresh()

        val edited = SidebarPrefs(order = listOf("todos", "inbox"), hidden = listOf("health"))
        assertFalse(repo.update(edited))
        assertEquals(edited, repo.state.value.prefs)
        assertEquals(NavigationSyncStatus.Error, repo.state.value.syncStatus)

        // Reconnect hello retries pending upload rather than overwriting with stale remote state.
        withTimeout(5000) { conn.events.subscriptionCount.first { it > 0 } }
        conn.events.emit(NavigationEvent(NavigationWire.decode("""{"pages":{},"sidebar_omitted":["inbox"]}""")))
        withTimeout(5000) { repo.state.first { it.sidebarOmitted == listOf("inbox") } }
        assertEquals(edited, repo.state.value.prefs)
        assertEquals(NavigationSyncStatus.Error, repo.state.value.syncStatus)
        failWrite = false
        conn.events.emit(Hello(hubId = "test-hub", resumed = false))
        withTimeout(5000) { repo.state.first { it.syncStatus == NavigationSyncStatus.Synced } }
        assertEquals(edited, repo.state.value.prefs)
        assertEquals(listOf("inbox"), repo.state.value.sidebarOmitted)
        assertEquals(NavigationSyncStatus.Synced, repo.state.value.syncStatus)
        assertEquals(2, api.puts.size)
    }

    @Test fun authoritativeV2ReadClearsStaleLocalOptInsWhilePreV2PreservesFallback() = withScope { scope ->
        val disk = ListSnapshotStore(temporary.newFolder())
        // 1. Pre-v2 (v1-only) hub: user opts in built-in pages locally via device fallback.
        val v1Conn = FakeConnection().apply {
            currentHello.value = SocketHello(1, Hello(features = listOf("navigation_sidebar_visibility_v1")))
        }
        val v1Api = FakeNavigationApi(fetch = { NavigationFetchResult.Loaded(SidebarPrefs.Empty, emptyList(), null) })
        val v1Repo = SidebarNavigationRepository(v1Api, v1Conn, scope, disk)
        withTimeout(5000) { v1Repo.state.first { it.syncStatus == NavigationSyncStatus.Synced && it.canEditVisibility } }
        assertFalse(v1Repo.state.value.canEditEnabled)
        assertTrue(v1Repo.setEnabled("inbox", true))
        assertTrue(v1Repo.setEnabled("settings", true))
        assertEquals(listOf("inbox", "settings"), v1Repo.state.value.sidebarEnabled)
        assertTrue(v1Api.enabledPatches.isEmpty())

        // Re-reading a pre-v2 hub whose GET omits sidebar_enabled retains the local fallback opt-ins.
        v1Repo.refresh()
        assertEquals(listOf("inbox", "settings"), v1Repo.state.value.sidebarEnabled)

        // 2. Hub upgrades to advertise navigation_sidebar_visibility_v2 and returns sidebar_enabled absent (null).
        val v2Conn = FakeConnection().apply {
            currentHello.value = SocketHello(2, Hello(features = listOf("navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2")))
        }
        val v2Api = FakeNavigationApi(fetch = { NavigationFetchResult.Loaded(SidebarPrefs.Empty, emptyList(), null) })
        val v2Repo = SidebarNavigationRepository(v2Api, v2Conn, scope, disk)
        withTimeout(5000) { v2Repo.state.first { it.syncStatus == NavigationSyncStatus.Synced && it.canEditEnabled } }
        assertTrue("Authoritative v2 read with absent sidebar_enabled must clear stale local cache", v2Repo.state.value.sidebarEnabled.isEmpty())

        // Cold restart after authoritative v2 clear also reads empty sidebarEnabled from disk.
        val restarted = SidebarNavigationRepository(null, null, scope, disk)
        restarted.refresh()
        assertTrue(restarted.state.value.sidebarEnabled.isEmpty())
    }

    @Test fun localOnlyBuiltInRestoreClearsStaleCachedOmission() = withScope { scope ->
        val disk = ListSnapshotStore(temporary.newFolder())
        // Seed disk cache with an omission from a previous v1-capable hub.
        val v1Api = FakeNavigationApi(fetch = { NavigationFetchResult.Loaded(SidebarPrefs.Empty, listOf("inbox", "kb"), emptyList()) })
        val v1Repo = SidebarNavigationRepository(v1Api, FakeConnection(), scope, disk)
        withTimeout(5000) { v1Repo.state.first { it.syncStatus == NavigationSyncStatus.Synced } }
        assertEquals(listOf("inbox", "kb"), v1Repo.state.value.sidebarOmitted)

        // Downgrade to LocalOnly (hub returns 404/405 or offline null api).
        val localRepo = SidebarNavigationRepository(null, null, scope, disk)
        localRepo.refresh()
        assertEquals(NavigationSyncStatus.LocalOnly, localRepo.state.value.syncStatus)
        assertEquals(listOf("inbox", "kb"), localRepo.state.value.sidebarOmitted)

        // Restoring built-in "inbox" locally clears its cached omission while leaving unrelated "kb" intact.
        assertTrue(localRepo.setEnabled("inbox", true))
        assertEquals(listOf("inbox"), localRepo.state.value.sidebarEnabled)
        assertEquals(listOf("kb"), localRepo.state.value.sidebarOmitted)

        // Disabling locally does not re-add an omission and persists cleanly to disk.
        val restarted = SidebarNavigationRepository(null, null, scope, disk)
        restarted.refresh()
        assertEquals(listOf("inbox"), restarted.state.value.sidebarEnabled)
        assertEquals(listOf("kb"), restarted.state.value.sidebarOmitted)
    }
}
