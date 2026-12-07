package persona.core.hub

import java.net.InetAddress
import java.net.URI
import java.security.MessageDigest
import java.util.Base64
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Endpoint
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.LocalProxyRoute
import persona.core.contracts.api.TunnelKind
import persona.core.hub.tunnel.FakeSocks5
import persona.core.hub.tunnel.HubTunnel
import persona.core.hub.tunnel.HubWays
import persona.core.hub.tunnel.SshIdentity

class OkHttpHubConnectionRecheckTest {
    private suspend fun OkHttpHubConnection.awaitRoute(url: String, millis: Long = 8_000) =
        withTimeout(millis) { route.first { it != null && endpointKey(it.endpoint.url) == endpointKey(url) } }!!

    private suspend fun OkHttpHubConnection.awaitOnline(millis: Long = 8_000) =
        withTimeout(millis) { state.first { it == ConnectionState.Online } }

    @Test fun directCenterEndpointIsKeptWhenAFasterRouteHasNotBeenMeasured() = runBlocking<Unit> {
        val certificate = HeldCertificate.Builder().commonName("center.example.test").build()
        val tls = HandshakeCertificates.Builder().heldCertificate(certificate).build()
        val tlsSockets = AtomicInteger()

        // Start with index 0 unhealthy so selectDirect() deterministically lands on index 1 (TLS), then make index 0 healthy.
        LoopbackHub(healthy = false, hubId = "center-hub").use { plaintext ->
            MockWebServer().use { tlsServer ->
                tlsServer.useHttps(tls.sslSocketFactory(), false)
                tlsServer.dispatcher = object : Dispatcher() {
                    override fun dispatch(request: RecordedRequest): MockResponse = when (request.requestUrl!!.encodedPath) {
                        "/api/v1/health" -> MockResponse().setBody("""{"ok":true,"hub_id":"center-hub"}""")
                        "/api/v1/ws" -> {
                            tlsSockets.incrementAndGet()
                            MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                                override fun onOpen(webSocket: WebSocket, response: Response) {
                                    webSocket.send("""{"type":"hello","hub_id":"center-hub","features":[],"endpoints":[]}""")
                                }
                            })
                        }
                        else -> MockResponse().setResponseCode(404)
                    }
                }
                tlsServer.start(InetAddress.getLoopbackAddress(), 0)
                val tlsUrl = tlsServer.url("/").newBuilder().host(InetAddress.getLoopbackAddress().hostAddress!!).build().toString()
                val tlsEndpoint = Endpoint(tlsUrl, "tailscale")

                OkHttpHubConnection(
                    HubConnectionConfig(
                        hubId = "center-hub",
                        fingerprint = fingerprint(certificate),
                        token = "test-token",
                        endpoints = listOf(plaintext.endpoint("lan"), tlsEndpoint),
                        version = "test",
                        center = true,
                    ),
                    HubNetwork("offline", available = false),
                    recheckMillis = 120,
                ).use { connection ->
                    connection.updateNetwork(HubNetwork("network"))
                    connection.awaitRoute(tlsEndpoint.url)
                    connection.awaitOnline()
                    assertFalse(connection.onMember())
                    assertEquals(1, tlsSockets.get())

                    // Both routes now verify; a recovered route without a material RTT gain must not replace TLS.
                    val probesAfterConnect = plaintext.probes.get()
                    plaintext.answerMillis = 90
                    plaintext.healthy = true
                    eventually { plaintext.probes.get() >= probesAfterConnect + 3 }

                    assertEquals(1, tlsSockets.get())
                    assertEquals(1L, connection.currentHello.value?.generation)
                    assertEquals(endpointKey(tlsEndpoint.url), endpointKey(connection.route.value!!.endpoint.url))
                }
            }
        }
    }

    @Test fun memberConnectionStaysOnlineWhenCenterRecoversAtComparableRtt() = runBlocking<Unit> {
        LoopbackHub(hubId = "member-hub").use { member ->
            LoopbackHub(healthy = false, hubId = "center-hub").use { centerPrimary ->
                LoopbackHub(healthy = false, hubId = "center-hub").use { centerSecondary ->
                    val centerMember = HubMember(
                        hubId = "center-hub",
                        fingerprint = null,
                        token = "center-token",
                        endpoints = listOf(centerPrimary.endpoint("lan"), centerSecondary.endpoint("tailscale")),
                        center = true,
                    )
                    OkHttpHubConnection(
                        HubConnectionConfig(
                            hubId = member.hubId,
                            fingerprint = null,
                            token = "member-token",
                            endpoints = listOf(member.endpoint("lan")),
                            version = "test",
                            members = listOf(centerMember),
                        ),
                        HubNetwork("offline", available = false),
                        recheckMillis = 150,
                    ).use { connection ->
                        connection.updateNetwork(HubNetwork("network"))
                        connection.awaitRoute(member.url)
                        connection.awaitOnline()
                        assertTrue(connection.onMember())

                        val memberRoute = connection.route.value
                        val probes = centerSecondary.probes.get()
                        centerSecondary.healthy = true
                        eventually { centerSecondary.probes.get() >= probes + 3 }
                        assertTrue(connection.route.value === memberRoute)
                        assertEquals(0, centerSecondary.opened.get())
                        assertTrue(connection.onMember())
                        assertEquals("member-token", connection.token)
                    }
                }
            }
        }
    }

    @Test fun automaticDialFallsBackWhenTheFastestIngressRejectsTheUpgrade() = runBlocking<Unit> {
        LoopbackHub().use { working ->
            LoopbackHub().use { fast ->
                working.answerMillis = 600
                fast.refused = setOf("test-token")
                OkHttpHubConnection(
                    HubConnectionConfig(working.hubId, null, "test-token",
                        listOf(working.endpoint("lan"), fast.endpoint("lan")), "test"),
                    HubNetwork("network"),
                ).use { connection ->
                    connection.awaitRoute(working.url)
                    connection.awaitOnline()
                    assertEquals(1, fast.authorizations.count { it.first == "/api/v1/ws" })
                    assertTrue(connection.request("/api/v1/ping").use { it.isSuccessful })
                }
            }
        }
    }

    @Test fun failedSpeculativeUpgradeFallsBackWithoutRevokingThePairing() = runBlocking<Unit> {
        LoopbackHub().use { active ->
            LoopbackHub(healthy = false).use { challenger ->
                challenger.refused = setOf("test-token")
                OkHttpHubConnection(
                    HubConnectionConfig(active.hubId, null, "test-token",
                        listOf(active.endpoint("lan"), challenger.endpoint("lan")), "test"),
                    HubNetwork("network"),
                    recheckMillis = 150,
                ).use { connection ->
                    val initial = connection.awaitRoute(active.url)
                    connection.awaitOnline()
                    active.answerMillis = 300
                    challenger.healthy = true

                    eventually { challenger.authorizations.any { it.first == "/api/v1/ws" } }
                    eventually { active.opened.get() == 2 }
                    val recovered = connection.awaitRoute(active.url)
                    assertFalse(recovered === initial)
                    assertTrue(connection.request("/api/v1/ping").use { it.isSuccessful })

                    val probes = challenger.probes.get()
                    eventually { challenger.probes.get() >= probes + 3 }
                    assertTrue(connection.route.value === recovered)
                    assertEquals(1, challenger.authorizations.count { it.first == "/api/v1/ws" })
                }
            }
        }
    }

    @Test fun tunnelConnectionStillRechecksAndReturnsToDirectCenterWhenDirectRecovers() = runBlocking<Unit> {
        val identity = SshIdentity(SshIdentity.generateSeed(), "persona-test")
        LoopbackHub(healthy = false, hubId = "center-hub", version = "1").use { directHub ->
            LoopbackHub(hubId = "center-hub", version = "1").use { tunnelTarget ->
                FakeSocks5().use { proxy ->
                    val tunnelTargetPort = URI(tunnelTarget.paired).port
                    val tunnel = HubTunnel(
                        hubId = "center-hub",
                        hubAddress = directHub.paired,
                        proxy = LocalProxyRoute(port = proxy.port, targetHost = "127.0.0.1", targetPort = tunnelTargetPort),
                    )
                    HubWays(identity = { identity }).use { ways ->
                        OkHttpHubConnection(
                            HubConnectionConfig(
                                hubId = "center-hub",
                                fingerprint = null,
                                token = "center-token",
                                endpoints = listOf(directHub.endpoint("lan")),
                                version = "test",
                                center = true,
                                tunnels = listOf(tunnel),
                            ),
                            HubNetwork("offline", available = false),
                            ways = ways,
                            tunnelRecheckMillis = 150,
                        ).use { connection ->
                            connection.updateNetwork(HubNetwork("network"))
                            connection.awaitOnline()
                            assertEquals(TunnelKind.Proxy, connection.tunnel.value?.kind)

                            directHub.healthy = true
                            connection.awaitRoute(directHub.url)
                            connection.awaitOnline()
                            assertNull(connection.tunnel.value)
                            assertFalse(connection.onMember())
                        }
                    }
                }
            }
        }
    }

    private fun fingerprint(certificate: HeldCertificate) = Base64.getUrlEncoder().withoutPadding().encodeToString(
        MessageDigest.getInstance("SHA-256").digest(certificate.certificate.publicKey.encoded),
    )
}
