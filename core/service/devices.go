package service

import (
	"sort"

	"github.com/cuihairu/herald/core/audience"
)

// §6 移动端下发路由（APP-M7-03，契约 docs/design/mobile-push-contract.md）：
// 受众规则选中移动通道（user: 引用展开）后，收件人的注册设备即端点——
// 与渠道选择正交：规则决定走不走移动，设备表决定推到哪几台（同用户
// 多设备全推、无择优）。设备端点 rides 既有投递链：Type=provider 实例、
// Target=push token，任务与投递行照旧落 app_deliveries，无旁路账本。

// DeviceSource surfaces the JWT-registered push devices as delivery
// endpoints. The adapter (serve 装配) owns the store read and the
// platform→provider routing; the service only merges the endpoints into
// its user reference expansion, so the device fan-out rides the same
// planning, queueing and delivery ledger as every static endpoint.
type DeviceSource interface {
	DeviceEndpoints(username string) []audience.Endpoint
}

// SetDeviceSource attaches the registered-device resolver. Nil (the
// default) keeps user references expanding from config recipients only.
func (s *NotificationService) SetDeviceSource(src DeviceSource) {
	s.devices = src
}

// platformProviderTypes maps a device platform to the provider types
// that can serve it (contract §6: Android 海外 fcm / 国内 jpush+getui,
// iOS apns, 鸿蒙 hmspush). Mirrors store's platform vocabulary — kept
// literal so core stays leaf (internal/store imports core, not back).
var platformProviderTypes = map[string][]string{
	"android": {"fcm", "jpush", "getui"},
	"ios":     {"apns"},
	"harmony": {"hmspush"},
}

// ProviderTypesForPlatform reports the provider types a device of the
// platform can deliver through; unknown platforms deliver nowhere.
func ProviderTypesForPlatform(platform string) []string {
	return platformProviderTypes[platform]
}

// PickDeviceProvider deterministically selects the provider instance a
// device's token rides: the lexicographically-first registered instance
// whose type serves the platform. One instance per platform keeps a
// token inside its own push namespace — an FCM token handed to JPush
// would fail and (worse) mark a healthy token invalid. Multi-channel
// per-platform routing wants a device-declared channel and waits for
// the first deployment that actually runs one; "" means no configured
// instance serves the platform and the device is skipped.
func PickDeviceProvider(platform string, instanceTypes map[string]string) string {
	serving := ProviderTypesForPlatform(platform)
	if len(serving) == 0 {
		return ""
	}
	served := make(map[string]bool, len(serving))
	for _, typ := range serving {
		served[typ] = true
	}
	var matches []string
	for name, typ := range instanceTypes {
		if served[typ] {
			matches = append(matches, name)
		}
	}
	if len(matches) == 0 {
		return ""
	}
	sort.Strings(matches)
	return matches[0]
}
