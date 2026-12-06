package io.github.cuihairu.herald.api

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonElement

/** Login body for POST /api/v1/auth/login (contract §3, M2-01/02 face). */
@Serializable
data class LoginRequest(val username: String, val password: String)

/** Login response body — login answers bare, the mobile faces wrap in [Envelope]. */
@Serializable
data class LoginResponse(val token: String, val user: HeraldUser? = null)

@Serializable
data class HeraldUser(
    val id: String,
    val username: String,
    val role: String = "user",
)

/**
 * Register-device body for POST /api/v1/mobile/register-device (contract §4).
 * Registration is the lifecycle's single entry: fresh bind, token refresh,
 * device rebind and invalid-row revival all land here as an upsert by token.
 */
@Serializable
data class RegisterDeviceRequest(
    val platform: String,
    @SerialName("push_token") val pushToken: String,
    val environment: String = "production",
    @SerialName("app_version") val appVersion: String = "",
)

/** One row of the user_devices table as the server returns it. */
@Serializable
data class UserDevice(
    val id: String,
    val username: String,
    val platform: String,
    @SerialName("push_token") val pushToken: String,
    val environment: String = "production",
    @SerialName("app_version") val appVersion: String? = null,
    val status: String = "active",
    @SerialName("created_at") val createdAt: Long = 0,
    @SerialName("last_seen_at") val lastSeenAt: Long = 0,
)

/**
 * One recipient-notification row (contract §1/§2). The row carries no
 * title — the ledger keeps delivery facts; [deepLink] is the in-app jump
 * target and the client renders it, never infers it.
 */
@Serializable
data class MobileNotification(
    val id: String,
    @SerialName("app_id") val appId: String = "",
    val provider: String = "",
    val status: String = "",
    val level: String? = null,
    val category: String? = null,
    @SerialName("created_at") val createdAt: Long = 0,
    @SerialName("deep_link") val deepLink: String,
    @SerialName("web_url") val webUrl: String? = null,
)

/** Shared {code, message, data} envelope of the mobile faces. */
@Serializable
data class Envelope(
    val code: Int = -1,
    val message: String = "",
    val data: JsonElement? = null,
)

@Serializable
internal data class DeviceListData(val devices: List<UserDevice> = emptyList())

@Serializable
internal data class NotificationListData(val notifications: List<MobileNotification> = emptyList())

/** A refused call: non-2xx HTTP or a non-zero envelope code. */
class HeraldApiException(val code: Int, override val message: String) : Exception(message)
