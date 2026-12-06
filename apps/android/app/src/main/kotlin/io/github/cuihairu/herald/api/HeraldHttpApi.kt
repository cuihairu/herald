package io.github.cuihairu.herald.api

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.decodeFromJsonElement
import java.io.IOException
import java.net.HttpURLConnection
import java.net.URL

/**
 * HTTP transport for the mobile contract faces (docs/design/mobile-push-contract.md).
 * Plain HttpURLConnection keeps the client dependency-light; all calls are
 * blocking and belong on a worker dispatcher. JWT rides the Authorization
 * header — device registration, unbinding and the notification list are
 * user-JWT faces only (contract §7: no anonymous registration surface).
 */
class HeraldHttpApi(private val json: Json = defaultJson) {

    /** Server base, normalized by [io.github.cuihairu.herald.HeraldUrl.normalizeBaseUrl]. */
    var baseUrl: String = ""

    /** Bearer token from [login]; empty until the first successful login. */
    var jwt: String = ""

    /** Login (POST /api/v1/auth/login). Answers bare, not envelope-wrapped. */
    fun login(username: String, password: String): LoginResponse {
        val conn = open("/api/v1/auth/login", method = "POST", authed = false)
        conn.setRequestProperty("Content-Type", "application/json")
        writeBody(conn, json.encodeToString(LoginRequest.serializer(), LoginRequest(username, password)))
        return read(conn) { body ->
            if (conn.responseCode / 100 != 2) throw decodeError(conn, body)
            json.decodeFromString(LoginResponse.serializer(), body)
        }
    }

    /** Register or refresh this device (POST /api/v1/mobile/register-device). */
    fun registerDevice(request: RegisterDeviceRequest): UserDevice {
        val conn = open("/api/v1/mobile/register-device", method = "POST")
        conn.setRequestProperty("Content-Type", "application/json")
        writeBody(conn, json.encodeToString(RegisterDeviceRequest.serializer(), request))
        return read(conn) { body ->
            val env = envelope(conn, body)
            json.decodeFromJsonElement(UserDevice.serializer(), requireData(env))
        }
    }

    /** The caller's devices (GET /api/v1/mobile/devices), invalid rows included. */
    fun devices(): List<UserDevice> {
        val conn = open("/api/v1/mobile/devices", method = "GET")
        return read(conn) { body ->
            val env = envelope(conn, body)
            json.decodeFromJsonElement(DeviceListData.serializer(), requireData(env)).devices
        }
    }

    /** Unbind one device on logout (DELETE /api/v1/mobile/devices/{id}). */
    fun unregisterDevice(id: String) {
        val conn = open("/api/v1/mobile/devices/$id", method = "DELETE")
        read(conn) { body ->
            val env = envelope(conn, body)
            if (env.code != 0) throw HeraldApiException(env.code, env.message.ifEmpty { "request failed" })
            Unit
        }
    }

    /** Recipient notification list (GET /api/v1/mobile/notifications). */
    fun notifications(): List<MobileNotification> {
        val conn = open("/api/v1/mobile/notifications", method = "GET")
        return read(conn) { body ->
            val env = envelope(conn, body)
            json.decodeFromJsonElement(NotificationListData.serializer(), requireData(env)).notifications
        }
    }

    private fun open(path: String, method: String, authed: Boolean = true): HttpURLConnection {
        if (baseUrl.isEmpty()) throw IllegalStateException("server base url is not set")
        if (authed && jwt.isEmpty()) throw IllegalStateException("not logged in")
        val conn = (URL(baseUrl + path).openConnection() as HttpURLConnection).apply {
            requestMethod = method
            connectTimeout = 10_000
            readTimeout = 15_000
            if (authed) setRequestProperty("Authorization", "Bearer $jwt")
        }
        return conn
    }

    private fun writeBody(conn: HttpURLConnection, body: String) {
        conn.doOutput = true
        conn.outputStream.use { it.write(body.toByteArray(Charsets.UTF_8)) }
    }

    private fun <T> read(conn: HttpURLConnection, parse: (String) -> T): T {
        val stream = try {
            conn.inputStream
        } catch (e: IOException) {
            conn.errorStream ?: throw e
        }
        val body = stream?.bufferedReader(Charsets.UTF_8)?.use { it.readText() } ?: ""
        return try {
            parse(body)
        } catch (e: HeraldApiException) {
            throw e
        } catch (e: Exception) {
            throw HeraldApiException(conn.responseCode, "unreadable response: ${e.message}")
        } finally {
            conn.disconnect()
        }
    }

    private fun envelope(conn: HttpURLConnection, body: String): Envelope {
        if (conn.responseCode / 100 != 2) throw decodeError(conn, body)
        return try {
            json.decodeFromString(Envelope.serializer(), body)
        } catch (e: Exception) {
            throw HeraldApiException(conn.responseCode, "unreadable response: ${e.message}")
        }
    }

    private fun requireData(env: Envelope): kotlinx.serialization.json.JsonElement {
        if (env.code != 0) throw HeraldApiException(env.code, env.message.ifEmpty { "request failed" })
        return env.data ?: throw HeraldApiException(env.code, "response carries no data")
    }

    private fun decodeError(conn: HttpURLConnection, body: String): HeraldApiException {
        // Mobile faces wrap refusals in {code, message}; a proxy or a
        // non-JSON arm answers plain text — keep the HTTP status either way.
        return try {
            val env = json.decodeFromString(Envelope.serializer(), body)
            HeraldApiException(env.code, env.message.ifEmpty { "request failed (${conn.responseCode})" })
        } catch (e: Exception) {
            HeraldApiException(conn.responseCode, "request failed (${conn.responseCode})")
        }
    }

    companion object {
        val defaultJson: Json = Json { ignoreUnknownKeys = true }
    }
}
