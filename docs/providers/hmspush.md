# HMS Push (Huawei Push Kit)

Send push notifications to HarmonyOS / Android devices through Huawei's Push Kit REST API (AGC Push Kit), the vendor channel for Huawei and HarmonyOS devices.

## What It Does

The `hmspush` Builtin Provider calls the Push Kit REST API directly (`POST {endpoint}/v1/{project_id}/messages:send`, where `endpoint` defaults to `https://push-api.cloud.huawei.com`). Authentication is an AGC OAuth 2.0 access token obtained with the client credentials grant: `POST https://oauth-login.cloud.huawei.com/oauth2/v3/token` with `grant_type=client_credentials` plus the app's `client_id`/`client_secret` pair answers `{access_token, expires_in (one hour), token_type: Bearer}`, and every send carries it as `Authorization: Bearer`.

Each delivery target is one **push token** (the device token the Push Kit SDK hands the app after registration). Sending happens token by token, and one message has two carriers:

- Content (title/body) → the `message.android.notification` segment, which enters the system notification center
- Raw payload → the `message.data` JSON string, a passthrough that does not render by itself and is handed to the app by the Push Kit SDK callback — Herald's `deep_link` key (see the app-platform contract) rides here
- Unlike Getui, the two carriers are not mutually exclusive: a message with both Content and Raw shows the notification **and** delivers the data payload to the app
- Without a `click_action` the notification tap opens the app, where the in-app surface picks the story up

## Obtaining Credentials

Prerequisite: a [Huawei developer account](https://developer.huawei.com/) and an [AppGallery Connect](https://developer.huawei.com/consumer/cn/service/josp/agc/index.html) (AGC) project.

1. **Create the project/app**: in the AGC console create a project, then an app inside it (package name for Android, or a HarmonyOS app)
2. **Enable Push Kit**: app → **APIs & services** (or **Push Kit** in the left nav) → enable the push service
3. **Note the project_id**: project settings → **General** → the project's ID (not the app's — the send URL is project-scoped)
4. **Note the Client ID**: project settings → **General** → **App information** → the app's `Client ID` (a.k.a. APP ID)
5. **Note the Client Secret**: the same page → `Client secret`; it is equivalent to full push credentials and is used on the server side only
6. **Device token**: obtained after the app integrates the [Push Kit SDK](https://developer.huawei.com/consumer/hms/huawei-pushkit) via `getToken`/registration callbacks. Your business service stores the token and passes it in as the recipient at delivery time; Herald does not fetch tokens from Huawei.

## Sending Your First Message

Configure as below and start with `heraldd serve --config config.yaml` (**a push token recipient is required**):

```yaml
# config.yaml append (project_id/client_id/client_secret come from the steps above)
providers:
  hmspush:
    type: hmspush
    enabled: true
    config:
      project_id: "your_project_id"
      client_id: "your_client_id"
      client_secret: "$HMS_CLIENT_SECRET"   # see Environment Variables
```

```bash
curl -X POST http://127.0.0.1:8080/api/v1/notify \
  -H "Content-Type: application/json" \
  -d '{
    "type": "order.notice",
    "level": "info",
    "title": "Order shipped",
    "body": "Your order SF123456 has shipped",
    "channels": ["hmspush"],
    "recipients": {"hmspush": ["device-push-token"]}
  }'
```

The phone's notification center shows "Order shipped". Didn't arrive? Check that the token is current (tokens rotate when the app reinstalls or the SDK re-registers), that Push Kit is enabled for the app in AGC, and see the [Troubleshooting Guide](/guide/troubleshooting) and [Common Errors](#common-errors) below.

## Configuration

| Key | Required | Description | Default |
|----|------|------|--------|
| `project_id` | ✅ | The AGC **project** ID (a segment of the send URL; the app's own ID will not work) | None |
| `client_id` | ✅ | The app's Client ID (the OAuth `client_id`) | None |
| `client_secret` | ✅ | The app's Client secret (the OAuth `client_secret`, server side only) | None |
| `endpoint` | ❌ | Push Kit REST base (override for testing/proxy scenarios) | `https://push-api.cloud.huawei.com` |

Missing `project_id` / `client_id` / `client_secret` makes Provider creation fail immediately (`hmspush: project_id is required`, etc.); this is visible in the startup logs. A trailing `/` on `endpoint` is trimmed.

## Configuration Example

```yaml
providers:
  hmspush:
    type: hmspush
    enabled: true
    config:
      project_id: "your_project_id"
      client_id: "your_client_id"
      client_secret: "$HMS_CLIENT_SECRET"
      endpoint: "https://push-api.cloud.huawei.com"
```

## Environment Variables

When Herald loads config, it replaces any **string value starting with `$`** in the provider config with the value of the same-named environment variable (using the `$VAR` form, looked up as `VAR`). Note: the `"${VAR}"` form with braces is **not expanded** — use `$VAR`.

| Environment Variable | Config Key | Description |
|----------|-----------|------|
| `HMS_PROJECT_ID` | `project_id` | The AGC project ID (conventional name in `.env.example`) |
| `HMS_CLIENT_ID` | `client_id` | The app's Client ID |
| `HMS_CLIENT_SECRET` | `client_secret` | The app's Client secret |

## Message Templates and Limits

### Content Mapping

| Scenario | body structure |
|------|-----------|
| Notification with title/body | `message.android.notification{title,body}` |
| Pure Raw payload | `message.data` — the Raw JSON as a string, passed through to the app, not shown in the notification center |
| Both Content and Raw | Both are sent: the notification renders, `message.data` reaches the app callback (this is how `deep_link` rides along) |

- Push Kit marks both `notification.title` and `body` as required; for a title-only or body-only message the other field falls back to the same value
- Content and Raw — at least one is required, otherwise you get `hmspush: payload needs content or raw data`
- Field length limits (title/body/data sizes) are enforced by the Push Kit server, not pre-checked by Herald; violations come back as `80100001` with `msg` naming the offending field

### Delivery Semantics

- Recipients are sent to one push token at a time (`message.token` carries exactly one token); partial failure is aggregated into `hmspush: N/M succeeded - failed: ...` (consistent with FCM/APNs/JPush/Getui), and an invalid token only counts as its own failure
- Business codes `80200001` (invalid token credential) / `80200003` (expired) trigger the passive refresh the docs recommend: drop the cached token, call the OAuth endpoint again, and retry once with the **same message** (AGC has no client-side request id to reuse — `requestId` in the response envelope is minted server-side, so the first attempt's id does not constrain the retry)
- The OAuth endpoint is rate limited like every token issuer; Herald caches the access token by the returned `expires_in` and refreshes 5 minutes early, and the refresh happens inside the cache lock — concurrent deliveries at cold start trigger only one token call
- An expires_in too small to survive the 5-minute margin floors to a one-minute deadline rather than going negative (so a pathological value cannot thrash the token endpoint per send)

### Capability Declaration

- `PayloadKinds`: `Content`, `Raw`
- `ContentFormats`: `plain`

### Retry Semantics

- Request timeouts, 408/429/5xx are wrapped by `httpclient` as retryable errors and go through unified retry
- Push Kit answers most business failures with the **matching non-2xx HTTP status plus the `{code, msg, requestId}` envelope**; the provider surfaces `hmspush: push failed (code {code}): {msg}` (preferring the envelope over the bare status text, so the failure class stays readable in logs), and the transport-level retry classification still applies to the HTTP status
- `80200001`/`80200003` are the sole exception: Herald has already done one passive refresh + retry inside the provider; if it keeps happening the client secret is wrong or the OAuth endpoint is being throttled

## Common Errors

### Fails at Startup

| Error | Cause and remedy |
|------|-----------|
| `hmspush: project_id is required` | project_id not configured (use the **project** ID, not the app ID) |
| `hmspush: client_id is required` | client_id not configured |
| `hmspush: client_secret is required` | client_secret not configured |
| `hmspush: payload needs content or raw data` | Both Content and Raw are empty |

### Business Codes Returned by the API

| code | HTTP | Meaning and remedy |
|------|------|-----------|
| `80000000` | 200 | Success |
| `80100001` | 400 | Invalid parameter; `msg` names the field (check title/body lengths, the token format, and that `project_id` matches the AGC project) |
| `80200001` | 401 | Access token invalid: Herald has already refreshed and retried once; if it keeps happening, the client_id/client_secret pair is wrong |
| `80200003` | 401 | Access token expired: same recovery as above; persistent occurrences point at clock drift or a throttled OAuth endpoint |

Error format: non-2xx HTTP responses surface as `hmspush: push failed (code {code}): {msg}` when the body carries the envelope, or as `unexpected status code: {code}, body: ...` when it does not (proxy garbage, empty body). For overall troubleshooting, see the [Troubleshooting Guide](/guide/troubleshooting).

## Security Recommendations

1. **The Client secret is equivalent to full push credentials**: keep it only in server-side environment variables / a secrets-management system, never in clients or code repositories; if you suspect a leak, reset it in the AGC console
2. **The access token is a global interface credential**: Herald caches it only in memory — never on disk, never in logs; `client_secret` is flagged by `core.SensitiveFields`, and the API returns a masked value when the config is queried
3. **The push token is a device identifier**: treat it as personal data and mind compliance when storing and transmitting it
4. **Don't exhaust the OAuth endpoint**: Herald already caches by `expires_in` and dedups concurrent refreshes; if you add signing instances of your own, keep the token request rate in mind

## Next Steps

- [Provider Overview](./overview.md) - see all Providers and how to enable them
- [Getui](./getui.md) - another domestic vendor push channel (Android/iOS/HarmonyOS)
- [JPush](./jpush.md) - another domestic vendor push channel (Android/iOS/HarmonyOS)
- [FCM](./fcm.md) - Android/Web push channel
- [Troubleshooting Guide](/guide/troubleshooting) - startup failure, message not delivered, retries not taking effect
