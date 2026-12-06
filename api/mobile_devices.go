package api

import (
	"github.com/cuihairu/herald/core/audience"
	"github.com/cuihairu/herald/core/runtime"
	"github.com/cuihairu/herald/core/service"
	"github.com/cuihairu/herald/internal/store"
)

// APP-M7-03 设备下发适配器：JWT 注册设备 → 投递端点。store 给设备行，
// runtime 给 provider 实例表；平台→实例的路由用契约 §6 的词表在
// service.PickDeviceProvider 里定（每平台确定性单实例，token 不跨推送
// 命名空间）。nil 安全：装配无 Mobile store 时源头不接，user 引用展开
// 维持纯 config 受众。
type registeredDevices struct {
	db      *store.DB
	runtime *runtime.Manager
}

// DeviceEndpoints resolves the username's active devices into endpoints
// — one per device, Type = the provider instance serving its platform,
// Target = the push token. A device read failure degrades to no device
// endpoints (the config-recipient fan-out is untouched); an invalid
// device or a platform no enabled provider serves is skipped.
func (d *registeredDevices) DeviceEndpoints(username string) []audience.Endpoint {
	devices, err := d.db.ListDevicesByUser(username)
	if err != nil {
		return nil
	}
	instanceTypes := d.instanceTypes()
	eps := make([]audience.Endpoint, 0, len(devices))
	for _, dev := range devices {
		if dev.Status != store.DeviceStatusActive {
			continue // 无效 token 不再下发（契约 §6 合资格设备）
		}
		name := service.PickDeviceProvider(dev.Platform, instanceTypes)
		if name == "" {
			continue // 没有已启用实例服务该平台：设备跳过，不跨命名空间硬投
		}
		eps = append(eps, audience.Endpoint{Type: name, Target: dev.PushToken})
	}
	return eps
}

// instanceTypes snapshots the enabled provider instances by type. The
// map is rebuilt per fan-out — provider registration changes take effect
// without a reload, and the read is a mutex-guarded copy.
func (d *registeredDevices) instanceTypes() map[string]string {
	out := make(map[string]string)
	for _, p := range d.runtime.GetProviders() {
		if !d.runtime.IsEnabled(p.Name()) {
			continue
		}
		out[p.Name()] = p.Type()
	}
	return out
}
