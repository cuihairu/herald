package io.github.cuihairu.herald

/**
 * Parsed push payload (contract §2/§6). App-platform dispatches reach FCM
 * with the notification section (title/body) plus a data map carrying the
 * row's `id` and `deep_link`; raw-payload channels may instead put
 * title/body in the data map. Parsing rules live here, free of android
 * imports, so the fallbacks stay unit-testable on the JVM.
 *
 * The client renders the jump target the server stamped and never infers
 * one: a payload without a delivery identity opens the list face, and an
 * explicit deep_link that fails §2 parsing falls back to the delivery id.
 */
data class HeraldPushPayload(
    val title: String,
    val body: String,
    val deliveryId: String?,
    val deepLink: String?,
) {
    companion object {
        const val KEY_DELIVERY_ID = "id"
        const val KEY_DEEP_LINK = "deep_link"
        const val KEY_TITLE = "title"
        const val KEY_BODY = "body"
        const val DEFAULT_TITLE = "Herald"

        fun parse(
            data: Map<String, String>,
            notificationTitle: String? = null,
            notificationBody: String? = null,
        ): HeraldPushPayload {
            val deliveryId = data[KEY_DELIVERY_ID]?.trim()?.takeIf { it.isNotEmpty() }
            val legacy = data["delivery_id"]?.trim()?.takeIf { it.isNotEmpty() }
            val stamped = HeraldDeepLink.parse(data[KEY_DEEP_LINK]) as? HeraldDeepLink.Delivery
            val id = stamped?.id ?: deliveryId ?: legacy
            return HeraldPushPayload(
                title = notificationTitle?.takeIf { it.isNotBlank() }
                    ?: data[KEY_TITLE]?.takeIf { it.isNotBlank() }
                    ?: DEFAULT_TITLE,
                body = notificationBody ?: data[KEY_BODY] ?: "",
                deliveryId = id,
                deepLink = if (id == null) null else "herald://delivery/$id",
            )
        }
    }
}