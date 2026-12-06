package io.github.cuihairu.herald

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class HeraldPushPayloadTest {

    @Test
    fun deliveryIdFromData() {
        val payload = HeraldPushPayload.parse(mapOf("id" to "dlv_1"))
        assertEquals("dlv_1", payload.deliveryId)
        assertEquals("herald://delivery/dlv_1", payload.deepLink)
    }

    @Test
    fun stampedDeepLinkWins() {
        val payload = HeraldPushPayload.parse(
            mapOf("id" to "dlv_1", "deep_link" to "herald://delivery/dlv_2"),
        )
        assertEquals("dlv_2", payload.deliveryId)
        assertEquals("herald://delivery/dlv_2", payload.deepLink)
    }

    @Test
    fun foreignDeepLinkFallsBackToId() {
        val payload = HeraldPushPayload.parse(
            mapOf("id" to "dlv_9", "deep_link" to "herald://stats/app_1"),
        )
        assertEquals("dlv_9", payload.deliveryId)
        assertEquals("herald://delivery/dlv_9", payload.deepLink)
    }

    @Test
    fun noIdentityStaysNull() {
        val payload = HeraldPushPayload.parse(mapOf("title" to "deploy"))
        assertNull(payload.deliveryId)
        assertNull(payload.deepLink)
    }

    @Test
    fun notificationSectionWinsForText() {
        val payload = HeraldPushPayload.parse(
            data = mapOf("title" to "stale", "body" to "old"),
            notificationTitle = "disk full",
            notificationBody = "on /dev/sda1",
        )
        assertEquals("disk full", payload.title)
        assertEquals("on /dev/sda1", payload.body)
    }

    @Test
    fun dataBodyWhenNoNotificationBody() {
        val payload = HeraldPushPayload.parse(mapOf("body" to "deploy finished"))
        assertEquals("deploy finished", payload.body)
    }

    @Test
    fun defaultsWhenNothingCarriesText() {
        val payload = HeraldPushPayload.parse(mapOf("id" to "dlv_3"))
        assertEquals("Herald", payload.title)
        assertEquals("", payload.body)
    }

    @Test
    fun blankDeliveryIdIsAbsent() {
        val payload = HeraldPushPayload.parse(mapOf("id" to "  "))
        assertNull(payload.deliveryId)
        assertNull(payload.deepLink)
    }

    @Test
    fun legacyDeliveryIdKeyStillJumps() {
        val payload = HeraldPushPayload.parse(mapOf("delivery_id" to "dlv_legacy"))
        assertEquals("dlv_legacy", payload.deliveryId)
        assertEquals("herald://delivery/dlv_legacy", payload.deepLink)
    }
}
