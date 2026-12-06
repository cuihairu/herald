package io.github.cuihairu.herald

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class HeraldDeepLinkTest {

    @Test
    fun parsesDeliveryLink() {
        val link = HeraldDeepLink.parse("herald://delivery/dlv_123") as HeraldDeepLink.Delivery
        assertEquals("dlv_123", link.id)
    }

    @Test
    fun stripsQueryAndFragment() {
        val link = HeraldDeepLink.parse("herald://delivery/dlv_9?from=push#x") as HeraldDeepLink.Delivery
        assertEquals("dlv_9", link.id)
    }

    @Test
    fun unknownHostFailsSafe() {
        assertNull(HeraldDeepLink.parse("herald://stats/app_1"))
        assertNull(HeraldDeepLink.parse("herald://brief/app_1"))
    }

    @Test
    fun foreignSchemeAndNullFail() {
        assertNull(HeraldDeepLink.parse("https://example.com/delivery/x"))
        assertNull(HeraldDeepLink.parse(null))
        assertNull(HeraldDeepLink.parse(""))
    }

    @Test
    fun emptyIdFails() {
        assertNull(HeraldDeepLink.parse("herald://delivery/"))
        assertNull(HeraldDeepLink.parse("herald://delivery"))
    }
}
