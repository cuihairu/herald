package io.github.cuihairu.herald.api

import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.io.BufferedReader
import java.io.Closeable
import java.io.IOException
import java.net.InetAddress
import java.net.ServerSocket
import java.net.Socket

/**
 * Transport-level tests against a hand-rolled stub serving the exact
 * shapes heraldd answers (api/handler_mobile.go, core/auth HandleLogin):
 * login bare, mobile faces in {code, message, data} envelopes. A raw
 * ServerSocket keeps the stub off android.jar (com.sun.net.httpserver is
 * not on the unit-test compile classpath).
 */
class HeraldHttpApiTest {

    private lateinit var server: StubHeraldServer
    private lateinit var api: HeraldHttpApi

    @Before
    fun start() {
        server = StubHeraldServer()
        api = HeraldHttpApi(HeraldHttpApi.defaultJson)
        api.baseUrl = server.baseUrl
        api.jwt = "jwt-abc"
    }

    @After
    fun stop() {
        server.close()
    }

    @Test
    fun loginParsesBareResponseAndStoresToken() {
        val login = api.login("herald-user", "pw")
        assertEquals("jwt-abc", login.token)
        assertEquals("herald-user", login.user?.username)
        assertNull(server.auth("login"))
    }

    @Test
    fun loginRefusalCarriesServerMessage() {
        try {
            api.login("nobody", "pw")
            throw AssertionError("expected refusal")
        } catch (e: HeraldApiException) {
            assertEquals(401, e.code)
            assertEquals("invalid username or password", e.message)
        }
    }

    @Test
    fun registerDeviceDecodesUpsertRow() {
        val device = api.registerDevice(
            RegisterDeviceRequest(platform = "android", pushToken = "it-1", appVersion = "0.1.0"),
        )
        assertEquals("dev_1", device.id)
        assertEquals("android", device.platform)
        assertTrue(server.path.contains("/api/v1/mobile/register-device"))
        assertEquals("Bearer jwt-abc", server.auth("/api/v1/mobile/register-device"))
    }

    @Test
    fun devicesListDecodesRows() {
        val devices = api.devices()
        assertEquals(1, devices.size)
        assertEquals("dev_1", devices[0].id)
        assertEquals("Bearer jwt-abc", server.auth("/api/v1/mobile/devices"))
    }

    @Test
    fun notificationsDecodeRowsWithJumpTargets() {
        val rows = api.notifications()
        assertEquals(1, rows.size)
        val row = rows[0]
        assertEquals("dlv_9", row.id)
        assertEquals("herald://delivery/dlv_9", row.deepLink)
        assertEquals("http://host/my-apps/app_1", row.webUrl)
    }

    @Test
    fun nonZeroEnvelopeCodeRefuses() {
        try {
            api.unregisterDevice("stale")
            throw AssertionError("expected refusal")
        } catch (e: HeraldApiException) {
            assertEquals(403, e.code)
            assertTrue(e.message.contains("jwt"))
        }
    }

    @Test
    fun deviceNotFoundKeepsStatusAndMessage() {
        try {
            api.unregisterDevice("gone")
            throw AssertionError("expected refusal")
        } catch (e: HeraldApiException) {
            assertEquals(404, e.code)
            assertEquals("device not found", e.message)
        }
    }

    @Test
    fun nonJsonErrorBodyKeepsHttpStatus() {
        try {
            api.unregisterDevice("html")
            throw AssertionError("expected refusal")
        } catch (e: HeraldApiException) {
            assertEquals(502, e.code)
            assertTrue(e.message.contains("502"))
        }
    }

    @Test
    fun missingBaseUrlOrTokenRefusesBeforeNetwork() {
        val fresh = HeraldHttpApi()
        try {
            fresh.notifications()
            throw AssertionError("expected refusal")
        } catch (e: IllegalStateException) {
            assertTrue(e.message!!.contains("base url"))
        }
        fresh.baseUrl = "http://127.0.0.1:1"
        try {
            fresh.notifications()
            throw AssertionError("expected refusal")
        } catch (e: IllegalStateException) {
            assertTrue(e.message!!.contains("not logged in"))
        }
    }
}

/**
 * Single-request-at-a-time stub: HeraldHttpApi opens one short-lived
 * connection per call, so a sequential accept loop is enough. Responses
 * are canned per path; the login path answers by request body.
 */
class StubHeraldServer : Closeable {

    private val server: ServerSocket =
        ServerSocket(0, 50, InetAddress.getByName("127.0.0.1"))

    private val thread = Thread {
        while (!server.isClosed) {
            val sock = try {
                server.accept()
            } catch (_: IOException) {
                return@Thread
            }
            try {
                handle(sock)
            } catch (_: Exception) {
                // A malformed probe must not kill the accept loop.
            }
        }
    }

    init {
        thread.isDaemon = true
        thread.start()
    }

    val baseUrl: String get() = "http://127.0.0.1:${server.localPort}"

    /** Path of the last served request. */
    var path: String = ""
        private set

    private val authHeaders = HashMap<String, String?>()

    fun auth(pathPrefix: String): String? = authHeaders[pathPrefix]

    override fun close() {
        server.close()
    }

    private fun handle(sock: Socket) {
        sock.use { s ->
            val reader = BufferedReader(s.getInputStream().bufferedReader(Charsets.UTF_8))
            val requestLine = reader.readLine() ?: return
            val parts = requestLine.split(" ")
            if (parts.size < 2) return
            val method = parts[0]
            val rawPath = parts[1]
            var auth: String? = null
            var contentLength = 0
            while (true) {
                val line = reader.readLine() ?: break
                if (line.isEmpty()) break
                if (line.startsWith("Authorization:", ignoreCase = true)) auth = line.substringAfter(':').trim()
                if (line.startsWith("Content-Length:", ignoreCase = true)) {
                    contentLength = line.substringAfter(':').trim().toIntOrNull() ?: 0
                }
            }
            var body = ""
            if (contentLength > 0) {
                val chars = CharArray(contentLength)
                var read = 0
                while (read < contentLength) {
                    val n = reader.read(chars, read, contentLength - read)
                    if (n < 0) break
                    read += n
                }
                body = String(chars, 0, read)
            }
            val pathNoQuery = rawPath.substringBefore('?')
            path = method + " " + pathNoQuery
            authHeaders[stubKey(pathNoQuery)] = auth

            val (status, bodyText) = when {
                pathNoQuery == "/api/v1/auth/login" ->
                    // The login stub keys off the body the same way
                    // core/auth keys off the username row.
                    if (body.contains("herald-user")) {
                        200 to """{"token":"jwt-abc","user":{"id":"usr_1","username":"herald-user","role":"user"}}"""
                    } else {
                        401 to """{"code":401,"message":"invalid username or password"}"""
                    }
                else -> canned(pathNoQuery)
            }
            write(sock, status, bodyText)
        }
    }

    private fun canned(path: String): Pair<Int, String> = when {
        path == "/api/v1/mobile/register-device" -> 200 to ENVELOPE_DEVICE
        path == "/api/v1/mobile/devices" -> 200 to ENVELOPE_DEVICES
        path == "/api/v1/mobile/notifications" -> 200 to ENVELOPE_NOTIFICATIONS
        path == "/api/v1/mobile/devices/dlv_dev" -> 200 to """{"code":0,"message":"ok"}"""
        path == "/api/v1/mobile/devices/stale" -> 200 to """{"code":403,"message":"device faces require user jwt authentication"}"""
        path == "/api/v1/mobile/devices/gone" -> 404 to """{"code":404,"message":"device not found"}"""
        path == "/api/v1/mobile/devices/html" -> 502 to "oops"
        else -> 404 to """{"code":404,"message":"no stub for $path"}"""
    }

    private fun stubKey(path: String): String = when {
        path == "/api/v1/auth/login" -> "login"
        else -> path
    }

    private fun write(sock: Socket, status: Int, body: String) {
        val bytes = body.toByteArray(Charsets.UTF_8)
        val head = "HTTP/1.1 $status stub\r\n" +
            "Content-Type: application/json\r\n" +
            "Content-Length: ${bytes.size}\r\n" +
            "Connection: close\r\n\r\n"
        sock.getOutputStream().apply {
            write(head.toByteArray(Charsets.UTF_8))
            write(bytes)
            flush()
        }
    }

    private companion object {
        const val ENVELOPE_DEVICE =
            """{"code":0,"message":"ok","data":{"id":"dev_1","username":"herald-user","platform":"android",""" +
            """"push_token":"it-1","environment":"production","app_version":"0.1.0","status":"active",""" +
            """"created_at":1,"last_seen_at":2}}"""
        const val ENVELOPE_DEVICES =
            """{"code":0,"message":"ok","data":{"devices":[{"id":"dev_1","username":"herald-user",""" +
            """"platform":"android","push_token":"it-1","status":"active"}]}}"""
        const val ENVELOPE_NOTIFICATIONS =
            """{"code":0,"message":"ok","data":{"notifications":[{"id":"dlv_9","app_id":"app_1",""" +
            """"provider":"log","status":"succeeded","category":"deploy","created_at":1700000000,""" +
            """"deep_link":"herald://delivery/dlv_9","web_url":"http://host/my-apps/app_1"}]}}"""
    }
}
