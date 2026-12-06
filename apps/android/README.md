# herald-android

The native Android client (M8): Kotlin + Jetpack Compose. The backend faces it consumes (JWT login, device registration, recipient notification list) are defined in [docs/design/mobile-push-contract.md](../../docs/design/mobile-push-contract.md) and were delivered by the M7 milestones.

## Layout

- `app/` — the application module (`io.github.cuihairu.herald`). `MainActivity` is the Compose shell the login / device / notification faces hang off (M8-02 onward).

## Build (Ubuntu, no IDE)

Requires JDK 17+ and an Android SDK (platform 35, build-tools 35). Point `ANDROID_HOME` at the SDK, or drop an uncommitted `local.properties` with `sdk.dir=<path>`:

```bash
cd apps/android
ANDROID_HOME=~/android-sdk ./gradlew assembleDebug        # debug APK → app/build/outputs/apk/debug/
ANDROID_HOME=~/android-sdk ./gradlew testDebugUnitTest    # JVM unit tests
```

## Emulator instrumentation

With an emulator online (visible via `adb devices`):

```bash
ANDROID_HOME=~/android-sdk ANDROID_SERIAL=emulator-5554 ./gradlew connectedDebugAndroidTest
```

`MainActivityTest` launches the activity under instrumentation and asserts the Compose tree renders the app title.

## Notes

- Versions live in `gradle/libs.versions.toml`; the Gradle wrapper is committed so no host Gradle install is needed (`./gradlew` bootstraps its own distribution).
- Push channels (FCM overseas / JPush domestic) arrive with M8-02; credentials stay server-side per the mobile contract — the app only holds a runtime push token.
