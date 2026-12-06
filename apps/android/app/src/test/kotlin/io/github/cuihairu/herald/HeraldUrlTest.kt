package io.github.cuihairu.herald

import org.junit.Assert.assertEquals
import org.junit.Test

class HeraldUrlTest {

    @Test
    fun trimsTrailingSlash() {
        assertEquals("http://10.0.2.2:8080", HeraldUrl.normalizeBaseUrl("http://10.0.2.2:8080/"))
    }

    @Test
    fun trimsMultipleTrailingSlashes() {
        assertEquals("https://herald.example.com", HeraldUrl.normalizeBaseUrl("https://herald.example.com///"))
    }

    @Test
    fun trimsSurroundingWhitespace() {
        assertEquals("http://10.0.2.2:8080", HeraldUrl.normalizeBaseUrl("  http://10.0.2.2:8080\n"))
    }

    @Test
    fun keepsInnerPath() {
        assertEquals("http://host:8080/base", HeraldUrl.normalizeBaseUrl("http://host:8080/base/"))
    }

    @Test
    fun emptyStaysEmpty() {
        assertEquals("", HeraldUrl.normalizeBaseUrl("   "))
    }
}
