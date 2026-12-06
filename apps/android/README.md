# herald-android

The native Android client (M8): Kotlin + Jetpack Compose. The backend faces it consumes (JWT login, device registration, recipient notification list) are defined in [docs/design/mobile-push-contract.md](../../docs/design/mobile-push-contract.md) and were delivered by the M7 milestones.

## Layout

- `app/` — the application module (`io.github.cuihairu.herald`).
  - Login face (JWT, contract §3) → registers the device (§4 upsert: fresh bind / token refresh / rebind all land on the same call).
  - Notification list (§1 recipient face) with server-stamped `deep_link` / `web_url` jump targets (§2 — the client renders, never infers).
  - `HeraldDeepLink` parses `herald://delivery/{id}`; the manifest handles the VIEW intent for push-time jumps.
  - Receive face: `HeraldFirebaseMessagingService` (token upsert + data-message handling) → `HeraldPush` posts one notification per delivery on the `herald-deliveries` channel, whose tap opens `MainActivity` with the server-stamped deep link (singleTask + `onNewIntent` route to the detail face). `HeraldPushPayload` holds the parse rules (notification section wins for text; `delivery_id`/`deep_link` data keys; fallback to the list when the payload carries no delivery identity).

## Build (Ubuntu, no IDE)

Requires JDK 17+ and an Android SDK (platform 35, build-tools 35). Point `ANDROID_HOME` at the SDK, or drop an uncommitted `local.properties` with `sdk.dir=<path>`:

```bash
cd apps/android
ANDROID_HOME=~/android-sdk ./gradlew assembleDebug        # debug APK → app/build/outputs/apk/debug/
ANDROID_HOME=~/android-sdk ./gradlew testDebugUnitTest    # JVM unit tests (API transport + deep link + push payload)
```

## Emulator instrumentation

With an emulator online (visible via `adb devices`):

```bash
ANDROID_HOME=~/android-sdk ANDROID_SERIAL=emulator-5554 ./gradlew connectedDebugAndroidTest
```

`MainActivityTest` launches the activity under instrumentation and asserts the Compose tree renders the app title.

### The faces end-to-end test (HeraldFacesITest)

Needs a reachable heraldd and instrumentation args; without `herald.server` the test skips so a bare run stays green offline:

```bash
# host: scratch server (throwaway sqlite + loopback creds, see build/m802 pattern)
build/m802/heraldd serve --config build/m802/accept.yaml &
adb -s emulator-5554 reverse tcp:8765 tcp:8765   # networkless AVD → host loopback

ANDROID_HOME=~/android-sdk ANDROID_SERIAL=emulator-5554 ./gradlew connectedDebugAndroidTest \
  -Pandroid.testInstrumentationRunnerArguments.herald.server=http://127.0.0.1:8765 \
  -Pandroid.testInstrumentationRunnerArguments.herald.user=<user> \
  -Pandroid.testInstrumentationRunnerArguments.herald.pass=<pass>
```

The chain: type server/user/pass → sign in (registers the device) → device card shows the bind → the seeded dispatch row (addressed `user:<name>`, category with an IM-class channel and urgent-enough global urgency) appears in the list → tap → the `herald://delivery/{id}` detail renders. On any wait timeout the test dumps the Compose tree under the `HERALD_FACES` logcat tag.

Text entry uses the `SetText` semantics action (`performTextReplacement`), not IME injection — CI emulators with a handicapped IME channel still accept it.

### The receive face test (HeraldPushITest)

Notification posting, the POST_NOTIFICATIONS gate, and a push tap deep-linking to the detail. The tap leg needs `herald.server` (like the faces test) and skips without it; the posting legs always run:

```bash
ANDROID_HOME=~/android-sdk ANDROID_SERIAL=emulator-5556 ./gradlew connectedDebugAndroidTest \
  -Pandroid.testInstrumentationRunnerArguments.herald.server=http://10.0.2.2:8765 \
  -Pandroid.testInstrumentationRunnerArguments.herald.user=heraldm802 \
  -Pandroid.testInstrumentationRunnerArguments.herald.pass=m802-accept-991
```

The chain: post a notification for a `delivery_id` payload (channel + title + tappable `contentIntent`) → post a fallback notification when the payload carries no delivery identity (tap opens the list) → log in against the scratch server → post for the seeded row → fire the notification's PendingIntent → the deep-link detail renders. The tests pre-grant POST_NOTIFICATIONS through `UiAutomation` before the activity launches so the runtime dialog never steals the compose window (a revoke is not tested: revoking a runtime permission kills the app process and takes the run down with it).

## Notes

- Versions live in `gradle/libs.versions.toml`; the Gradle wrapper is committed so no host Gradle install is needed (`./gradlew` bootstraps its own distribution).
- Push channels (FCM overseas / JPush domestic) arrive with the push anchor of M8-02; credentials stay server-side per the mobile contract — the app only holds a runtime push token. FCM transport needs a Firebase project (`google-services.json` + the google-services Gradle plugin) before the service is ever invoked; the payload handling itself is channel-agnostic and ships with this milestone. Until a vendor SDK lands, the bind uses an install-scoped placeholder token (`SessionStore.pushToken`), which exercises the register/refresh/rebind lifecycle but cannot receive vendor pushes.
- The session (JWT + server + username + token) lives in private-mode `SharedPreferences`.
