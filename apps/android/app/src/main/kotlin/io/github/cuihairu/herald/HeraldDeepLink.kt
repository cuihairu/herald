package io.github.cuihairu.herald

/**
 * Parser for the contract §2 jump targets: the server computes deep_link
 * and web_url on every list row and the client renders, never infers.
 * Today's in-app target is `herald://delivery/{id}`; unknown herald://
 * hosts parse to null so a future host fails safe instead of jumping.
 * Hand-parsed (no android.net.Uri) to stay unit-testable on the JVM.
 */
sealed interface HeraldDeepLink {
    data class Delivery(val id: String) : HeraldDeepLink

    companion object {
        private val delivery = Regex("^herald://delivery/([^/?#]+)")

        fun parse(raw: String?): HeraldDeepLink? {
            if (raw == null) return null
            val m = delivery.find(raw.trim()) ?: return null
            val id = m.groupValues[1]
            return Delivery(id)
        }
    }
}
