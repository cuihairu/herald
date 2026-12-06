package io.github.cuihairu.herald

/**
 * Small URL helpers shared by the upcoming API client (M8-02). Kept as
 * a plain object so they stay unit-testable on the JVM.
 */
object HeraldUrl {

    /**
     * Normalizes a user-provided Herald base URL: trims surrounding
     * whitespace and any trailing slashes, so "http://host:8080/" and
     * "  http://host:8080  " both store as "http://host:8080".
     */
    fun normalizeBaseUrl(raw: String): String = raw.trim().trimEnd('/')
}
