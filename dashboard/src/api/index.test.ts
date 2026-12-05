import { describe, it, expect, vi, beforeEach } from 'vitest'
import type { InternalAxiosRequestConfig, AxiosResponse } from 'axios'
import { api, heraldApi } from './index'

// 用自定义 adapter 截获请求：拦截器（注入 Authorization、解包 data）在真实
// axios 管线里执行，adapter 只负责按用例返回响应或抛错。
let seen: InternalAxiosRequestConfig | null = null

function useAdapter(handler: (config: InternalAxiosRequestConfig) => Promise<Partial<AxiosResponse>> | never) {
  api.defaults.adapter = (async (config: InternalAxiosRequestConfig) => {
    seen = config
    const out = await handler(config)
    return {
      data: out.data,
      status: out.status ?? 200,
      statusText: 'OK',
      headers: {},
      config,
    } as AxiosResponse
  }) as never
}

const ok = (data: any) => async () => ({ data })

describe('api', () => {
  beforeEach(() => {
    seen = null
    localStorage.clear()
  })

  it('is created with the fixed base URL and timeout', () => {
    expect(api.defaults.baseURL).toBe('/api/v1')
    expect(api.defaults.timeout).toBe(10000)
  })

  describe('request interceptor', () => {
    it('attaches the Bearer token when one is stored', async () => {
      localStorage.setItem('herald_token', 't-123')
      useAdapter(ok({ code: 0 }))
      await heraldApi.getStatus()
      expect((seen as InternalAxiosRequestConfig).headers.Authorization).toBe('Bearer t-123')
    })

    it('sends no Authorization header without a token', async () => {
      useAdapter(ok({ code: 0 }))
      await heraldApi.getStatus()
      expect((seen as InternalAxiosRequestConfig).headers.Authorization).toBeUndefined()
    })
  })

  describe('response interceptor', () => {
    it('unwraps res.data on success', async () => {
      useAdapter(ok({ code: 0, data: { status: 'running' } }))
      await expect(heraldApi.getStatus()).resolves.toEqual({ code: 0, data: { status: 'running' } })
    })

    it('logs and re-rejects on failure', async () => {
      const errSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
      api.defaults.adapter = (async () => {
        throw new Error('boom')
      }) as never
      await expect(heraldApi.getStatus()).rejects.toThrow('boom')
      expect(errSpy).toHaveBeenCalledWith('API Error:', expect.any(Error))
      errSpy.mockRestore()
    })
  })

  it('maps every endpoint onto the underlying instance', async () => {
    useAdapter(ok({ code: 0 }))

    await heraldApi.getStatus()
    expect(seen!.url).toBe('/status')
    expect(seen!.method).toBe('get')

    await heraldApi.getOverview()
    expect(seen!.url).toBe('/overview')

    await heraldApi.getMetricsHistory('6h')
    expect(seen!.url).toBe('/metrics/history')
    expect(seen!.params).toEqual({ window: '6h' })

    await heraldApi.getLogsTimeseries('1h')
    expect(seen!.url).toBe('/logs/timeseries')
    expect(seen!.params).toEqual({ window: '1h' })

    await heraldApi.getProviders()
    expect(seen!.url).toBe('/providers')

    await heraldApi.getWorkers()
    expect(seen!.url).toBe('/workers')

    await heraldApi.getQueue()
    expect(seen!.url).toBe('/queue')

    await heraldApi.getLogsStats()
    expect(seen!.url).toBe('/logs/stats')

    await heraldApi.getLogs({ page: 2 })
    expect(seen!.url).toBe('/logs')
    expect(seen!.params).toEqual({ page: 2 })

    await heraldApi.getProviderConfig('feishu')
    expect(seen!.url).toBe('/config/feishu')

    await heraldApi.enableProvider('feishu')
    expect(seen!.url).toBe('/providers/feishu/enable')
    expect(seen!.method).toBe('post')

    await heraldApi.disableProvider('feishu')
    expect(seen!.url).toBe('/providers/feishu/disable')

    await heraldApi.sendNotify({ title: 'hi' })
    expect(seen!.url).toBe('/notify')
    expect(seen!.data).toBe(JSON.stringify({ title: 'hi' }))

    await heraldApi.login({ username: 'a', password: 'b' })
    expect(seen!.url).toBe('/auth/login')
    expect(seen!.data).toBe(JSON.stringify({ username: 'a', password: 'b' }))

    await heraldApi.updateProviderConfig('feishu', { key: 'v' })
    expect(seen!.url).toBe('/config/feishu')
    expect(seen!.method).toBe('put')
    expect(seen!.data).toBe(JSON.stringify({ key: 'v' }))

    await heraldApi.getRules()
    expect(seen!.url).toBe('/rules')

    await heraldApi.getRule('p1')
    expect(seen!.url).toBe('/rules/p1')

    await heraldApi.createRule({ id: 'p1' })
    expect(seen!.url).toBe('/rules')
    expect(seen!.method).toBe('post')

    await heraldApi.updateRule('p1', { id: 'p1' })
    expect(seen!.url).toBe('/rules/p1')
    expect(seen!.method).toBe('put')

    await heraldApi.deleteRule('p1')
    expect(seen!.url).toBe('/rules/p1')
    expect(seen!.method).toBe('delete')

    await heraldApi.getGroups()
    expect(seen!.url).toBe('/groups')

    await heraldApi.getGroup('ops')
    expect(seen!.url).toBe('/groups/ops')

    await heraldApi.createGroup({ id: 'ops' })
    expect(seen!.url).toBe('/groups')
    expect(seen!.method).toBe('post')

    await heraldApi.updateGroup('ops', { id: 'ops' })
    expect(seen!.url).toBe('/groups/ops')
    expect(seen!.method).toBe('put')

    await heraldApi.deleteGroup('ops')
    expect(seen!.url).toBe('/groups/ops')
    expect(seen!.method).toBe('delete')

    await heraldApi.getRosters()
    expect(seen!.url).toBe('/rosters')

    await heraldApi.getRoster('ops-oncall')
    expect(seen!.url).toBe('/rosters/ops-oncall')

    await heraldApi.createRoster({ id: 'ops-oncall' })
    expect(seen!.url).toBe('/rosters')
    expect(seen!.method).toBe('post')

    await heraldApi.updateRoster('ops-oncall', { id: 'ops-oncall' })
    expect(seen!.url).toBe('/rosters/ops-oncall')
    expect(seen!.method).toBe('put')

    await heraldApi.deleteRoster('ops-oncall')
    expect(seen!.url).toBe('/rosters/ops-oncall')
    expect(seen!.method).toBe('delete')

    await heraldApi.getIncidents({ status: 'open' })
    expect(seen!.url).toBe('/incidents')
    expect(seen!.params).toEqual({ status: 'open' })

    await heraldApi.getIncident('inc-1')
    expect(seen!.url).toBe('/incidents/inc-1')

    await heraldApi.getAlert('a-1')
    expect(seen!.url).toBe('/alerts/a-1')

    await heraldApi.ackAlert('a-1', { acked_by: 'ops' })
    expect(seen!.url).toBe('/alerts/a-1/ack')
    expect(seen!.method).toBe('post')
    expect(seen!.data).toBe(JSON.stringify({ acked_by: 'ops' }))

    await heraldApi.getKeys()
    expect(seen!.url).toBe('/keys')

    await heraldApi.createKey({ name: 'CI 发布机' })
    expect(seen!.url).toBe('/keys')
    expect(seen!.method).toBe('post')
    expect(seen!.data).toBe(JSON.stringify({ name: 'CI 发布机' }))

    await heraldApi.revokeKey('k1')
    expect(seen!.url).toBe('/keys/k1')
    expect(seen!.method).toBe('delete')

    await heraldApi.changePassword({ old_password: 'o', new_password: 'n' })
    expect(seen!.url).toBe('/auth/password')
    expect(seen!.method).toBe('post')
    expect(seen!.data).toBe(JSON.stringify({ old_password: 'o', new_password: 'n' }))

    await heraldApi.getAudiences()
    expect(seen!.url).toBe('/audiences')

    await heraldApi.getAudienceSurfaces('ops')
    expect(seen!.url).toBe('/audiences/ops/surfaces')

    await heraldApi.getAudienceRelations('ops')
    expect(seen!.url).toBe('/audiences/ops/relations')

    await heraldApi.getFeeds()
    expect(seen!.url).toBe('/feeds')

    await heraldApi.getTemplates()
    expect(seen!.url).toBe('/templates')

    await heraldApi.createTemplate({ id: 't' })
    expect(seen!.url).toBe('/templates/create')
    expect(seen!.method).toBe('post')

    await heraldApi.deleteTemplate('t')
    expect(seen!.url).toBe('/templates/t')
    expect(seen!.method).toBe('delete')

    await heraldApi.getApps()
    expect(seen!.url).toBe('/apps')

    // Console 我的应用（APP-M4-04/02）：owner 隔离脸 + 统计窗口参数。
    await heraldApi.getMyApps({ stats_window: '24h' })
    expect(seen!.url).toBe('/console/apps')
    expect(seen!.params).toEqual({ stats_window: '24h' })

    await heraldApi.createMyApp({ display_name: '订单服务', owner_username: 'bob' })
    expect(seen!.url).toBe('/console/apps')
    expect(seen!.method).toBe('post')
    expect(seen!.data).toBe(JSON.stringify({ display_name: '订单服务', owner_username: 'bob' }))

    await heraldApi.getMyApp('her_x')
    expect(seen!.url).toBe('/console/apps/her_x')

    await heraldApi.rotateMyAppSecret('her_x')
    expect(seen!.url).toBe('/console/apps/her_x/secrets')
    expect(seen!.method).toBe('post')

    await heraldApi.revokeMyAppSecret('her_x', 'sec_y')
    expect(seen!.url).toBe('/console/apps/her_x/secrets/sec_y')
    expect(seen!.method).toBe('delete')

    // 详情页统计与投递记录（APP-M4-03）。
    await heraldApi.getMyAppStats('her_x', '7d')
    expect(seen!.url).toBe('/console/apps/her_x/stats')
    expect(seen!.params).toEqual({ window: '7d' })

    await heraldApi.getMyAppDeliveries('her_x', { status: 'failed', offset: 50 })
    expect(seen!.url).toBe('/console/apps/her_x/deliveries')
    expect(seen!.params).toEqual({ status: 'failed', offset: 50 })

    // 简报开关与预览（APP-M5-02）。
    await heraldApi.setMyAppBrief('her_x', false)
    expect(seen!.url).toBe('/console/apps/her_x/brief')
    expect(seen!.method).toBe('post')
    expect(seen!.data).toBe(JSON.stringify({ enabled: false }))

    await heraldApi.getMyAppBriefPreview('her_x')
    expect(seen!.url).toBe('/console/apps/her_x/brief/preview')
    expect(seen!.method).toBe('get')
  })
})
