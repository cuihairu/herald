package io.github.cuihairu.herald

import android.content.Context

/** Package version name as registered in register-device (contract §4). */
internal fun appVersion(context: Context): String = try {
    context.packageManager.getPackageInfo(context.packageName, 0).versionName ?: ""
} catch (_: Exception) {
    ""
}