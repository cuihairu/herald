import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Routes, Route } from 'react-router-dom'
import { message } from 'antd'

vi.mock('../api', () => ({
  heraldApi: {
    getMyApp: vi.fn(),
    getMyAppStats: vi.fn(),
    getMyAppDeliveries: vi.fn(),
    getMyAppBriefPreview: vi.fn(),
    setMyAppBrief: vi.fn(),
  },
}))

import AppDetailPage from './AppDetailPage'
import { heraldApi } from '../api'

const apiMocks = vi.mocked(heraldApi)
const user = userEvent.setup()
const appId = 'her_detail0001detail'

function arr(len: number, idx: number, v: number) {
  return Array.from({ length: len }, (_, i) => (i === idx ? v : 0))
}

// 24h 视图：当前窗 5 条（3 失败侧），前窗 8 条——发送环比 -3、失败环比 +1，
// 两个符号都要走到。趋势 webhook 在第 21 桶 2 条、email 1 条；失败段
// webhook 在第 22 桶。
const stats24 = {
  app_id: appId,
  window: '24h',
  since: '2026-12-05T16:00:00Z',
  until: '2026-12-06T16:00:00Z',
  bucket: 'hour',
  current: {
    total: 5,
    by_status: { delivered: 1, failed: 2, dead: 1, delivering: 1 },
    by_provider: { webhook: 3, email: 2 },
    by_level: {},
    by_day: [],
    success_rate: 0.25,
  },
  previous: {
    total: 8,
    by_status: { delivered: 6, failed: 2, dead: 0, delivering: 0 },
    by_provider: {},
    by_level: {},
    by_day: [],
    success_rate: 0.75,
  },
  prev_since: '2026-12-04T16:00:00Z',
  prev_until: '2026-12-05T16:00:00Z',
  trend: {
    ts: Array.from({ length: 24 }, (_, i) => 1764900000 + i * 3600),
    total: { webhook: arr(24, 21, 2), email: arr(24, 21, 1) },
    failed: { webhook: arr(24, 22, 2), email: arr(24, 21, 1) },
  },
  failure_top: [
    { provider: 'webhook', count: 2 },
    { provider: 'email', count: 1 },
  ],
}

// 7 天视图：仅趋势——无环比、日桶。
const stats7 = {
  app_id: appId,
  window: '7d',
  since: '2026-11-30T00:00:00Z',
  until: '2026-12-07T00:00:00Z',
  bucket: 'day',
  current: {
    total: 12,
    by_status: { delivered: 10, failed: 1, dead: 1, delivering: 0 },
    by_provider: { webhook: 9, email: 3 },
    by_level: {},
    by_day: [],
    success_rate: 10 / 12,
  },
  previous: null,
  trend: {
    ts: Array.from({ length: 7 }, (_, i) => 1764900000 + i * 86400),
    total: { webhook: arr(7, 3, 2) },
    failed: { webhook: arr(7, 4, 1) },
  },
  failure_top: [{ provider: 'webhook', count: 2 }],
}

const deliveries = [
  { id: 'd1', provider: 'webhook', status: 'delivered', category: 'deploy', audience_id: 'ops', retry_count: 0, last_error: '', created_at: '2026-12-06T10:00:00Z' },
  { id: 'd2', provider: 'email', status: 'failed', category: 'alerts', audience_id: 'ops', retry_count: 3, last_error: 'smtp 550 mailbox unavailable', created_at: '2026-12-06T09:00:00Z' },
  { id: 'd3', provider: 'webhook', status: 'dead', category: 'alerts', audience_id: 'ops', retry_count: 5, last_error: 'attempts exhausted', created_at: '2026-12-06T08:00:00Z' },
  { id: 'd4', provider: 'email', status: 'delivering', category: 'deploy', audience_id: 'ops', retry_count: 1, last_error: '', created_at: '2026-12-06T07:00:00Z' },
]

const appEnabled = {
  app_id: appId, display_name: '订单服务通知', owner_username: 'alice',
  status: 'enabled', created_at: '2026-11-01T10:00:00Z',
}

// 简报预览脸（APP-M5-02）：绑定臂（channels + 无诊断）与未绑定臂
// （诊断 + 无 channels）共用一份文本。
const briefBound = {
  app_id: appId, enabled: true, mode: 'daily',
  since: '2026-12-05T01:00:00Z', until: '2026-12-06T01:00:00Z',
  text: '[Herald 日报] app=订单服务通知 (' + appId + ')\n发送 5 ｜ 成功率 25.0%',
  channels: ['email:alice@example.com'],
}

// 真实 Router 挂载：useParams 吃 :appId，返回列表按钮落到列表路由标记。
function renderPage() {
  render(
    <MemoryRouter initialEntries={['/my-apps/' + appId]}>
      <Routes>
        <Route path="/my-apps" element={<div>列表页标记</div>} />
        <Route path="/my-apps/:appId" element={<AppDetailPage />} />
      </Routes>
    </MemoryRouter>,
  )
}

function lastRowsCall() {
  const calls = apiMocks.getMyAppDeliveries.mock.calls
  return calls.length > 0 ? calls[calls.length - 1][1] : undefined
}

describe('AppDetailPage', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    apiMocks.getMyApp.mockResolvedValue({ data: { app: appEnabled, secrets: [] } })
    apiMocks.getMyAppStats.mockResolvedValue({ data: stats24 })
    apiMocks.getMyAppDeliveries.mockResolvedValue({
      data: { deliveries, total: deliveries.length, offset: 0, limit: 50 },
    })
    apiMocks.getMyAppBriefPreview.mockResolvedValue({ data: briefBound })
    apiMocks.setMyAppBrief.mockResolvedValue({ data: { app_id: appId, enabled: false } })
  })

  it('renders the 24h overview: KPI deltas, rate, trend, failure top and records', async () => {
    renderPage()
    expect(await screen.findByText('订单服务通知')).toBeInTheDocument()
    expect(screen.getByText(appId)).toBeInTheDocument()
    expect(screen.getByText('25.0%')).toBeInTheDocument()
    expect(screen.getByText('-3 vs 前 24 小时')).toBeInTheDocument()
    expect(screen.getByText('+1 vs 前 24 小时')).toBeInTheDocument()
    expect(screen.getByText('全部失败 →')).toBeInTheDocument()
    // 四种投递状态与最后错误的两种臂（有错误串 / 空兜底）都在表里。
    expect(screen.getByText('已送达')).toBeInTheDocument()
    expect(screen.getByText('死信')).toBeInTheDocument()
    expect(screen.getByText('投递中')).toBeInTheDocument()
    expect(screen.getAllByText('失败').length).toBeGreaterThanOrEqual(2)
    expect(screen.getByText('smtp 550 mailbox unavailable')).toBeInTheDocument()
    expect(screen.getAllByText('—').length).toBeGreaterThanOrEqual(1)
    // 渠道下拉选项来自趋势数据（去重排序后两个渠道）。
    expect(apiMocks.getMyAppStats).toHaveBeenCalledWith(appId, '24h')
    expect(lastRowsCall()).toEqual({ offset: 0, limit: 50 })
  })

  it('jumps from a chart segment to the records filtered by channel and bucket window', async () => {
    renderPage()
    const seg = await screen.findByTitle('webhook · 2 条，点击按该渠道与时段过滤投递记录')
    await user.click(seg)
    const ts = 1764900000 + 21 * 3600
    await waitFor(() =>
      expect(lastRowsCall()).toEqual({
        provider: 'webhook',
        since: new Date(ts * 1000).toISOString(),
        until: new Date((ts + 3600) * 1000).toISOString(),
        offset: 0,
        limit: 50,
      }),
    )
  })

  it('jumps from the failure top to all failed records', async () => {
    renderPage()
    await user.click(await screen.findByText('全部失败 →'))
    await waitFor(() =>
      expect(lastRowsCall()).toEqual({ status: 'failed', offset: 0, limit: 50 }),
    )
  })

  it('filters records by status and provider selects and clears them again', async () => {
    renderPage()
    // 选项文本（死信/email）在表格里也出现，点开下拉后用选项内容类定位。
    const statusSelect = (await screen.findByText('全部状态')).closest('.ant-select')!
    await user.click(statusSelect.querySelector('.ant-select-content')!)
    await user.click(await screen.findByText('死信', { selector: '.ant-select-item-option-content' }))
    await waitFor(() => expect(lastRowsCall()).toEqual({ status: 'dead', offset: 0, limit: 50 }))
    const provSelect = (await screen.findByText('全部渠道')).closest('.ant-select')!
    await user.click(provSelect.querySelector('.ant-select-content')!)
    await user.click(await screen.findByText('email', { selector: '.ant-select-item-option-content' }))
    await waitFor(() =>
      expect(lastRowsCall()).toEqual({ status: 'dead', provider: 'email', offset: 0, limit: 50 }),
    )
    await user.click(await screen.findByText('清除过滤'))
    await waitFor(() => expect(lastRowsCall()).toEqual({ offset: 0, limit: 50 }))
  })

  it('renders the explicit empty states when the window has no rows', async () => {
    apiMocks.getMyAppStats.mockResolvedValue({
      data: {
        ...stats24,
        current: { total: 0, by_status: {}, by_provider: {}, by_level: {}, by_day: [], success_rate: null },
        previous: { total: 0, by_status: {}, by_provider: {}, by_level: {}, by_day: [], success_rate: null },
        trend: { ts: stats24.trend.ts, total: {}, failed: {} },
        failure_top: [],
      },
    })
    apiMocks.getMyAppDeliveries.mockResolvedValue({
      data: { deliveries: [], total: 0, offset: 0, limit: 50 },
    })
    renderPage()
    expect(await screen.findByText('窗口内无投递')).toBeInTheDocument()
    expect(screen.getByText('窗口内无失败投递')).toBeInTheDocument()
    expect(screen.getByText('—')).toBeInTheDocument()
    expect(lastRowsCall()).toEqual({ offset: 0, limit: 50 })
  })

  it('switches to the 7d view: no comparison, day-bucket jumps, disabled tag', async () => {
    apiMocks.getMyApp.mockResolvedValue({
      data: { app: { ...appEnabled, status: 'disabled' }, secrets: [] },
    })
    apiMocks.getMyAppStats.mockImplementation((_id: string, win: string) =>
      Promise.resolve({ data: win === '7d' ? stats7 : stats24 }),
    )
    renderPage()
    expect(await screen.findByText('-3 vs 前 24 小时')).toBeInTheDocument()
    expect(screen.getByText('停用')).toBeInTheDocument()
    await user.click(screen.getByText('7 天'))
    expect(await screen.findByText('7 天视图仅展示趋势，不做环比')).toBeInTheDocument()
    expect(screen.queryByText(/vs 前 24 小时/)).not.toBeInTheDocument()
    expect(apiMocks.getMyAppStats).toHaveBeenLastCalledWith(appId, '7d')
    // 日桶的点击跳转：时段跨度按天。
    const seg = await screen.findByTitle('webhook · 2 条，点击按该渠道与时段过滤投递记录')
    await user.click(seg)
    const ts = 1764900000 + 3 * 86400
    await waitFor(() =>
      expect(lastRowsCall()).toEqual({
        provider: 'webhook',
        since: new Date(ts * 1000).toISOString(),
        until: new Date((ts + 86400) * 1000).toISOString(),
        offset: 0,
        limit: 50,
      }),
    )
  })

  it('shows an alert when the app detail fails to load', async () => {
    apiMocks.getMyApp.mockRejectedValue(new Error('detail offline'))
    renderPage()
    expect(await screen.findByText('detail offline')).toBeInTheDocument()
  })

  it('shows an alert when the stats fail to load', async () => {
    apiMocks.getMyAppStats.mockRejectedValue(new Error('stats offline'))
    renderPage()
    expect(await screen.findByText('stats offline')).toBeInTheDocument()
  })

  it('surfaces a message when the records fail to load', async () => {
    const errSpy = vi.spyOn(message, 'error').mockImplementation(() => '' as never)
    apiMocks.getMyAppDeliveries.mockRejectedValue(new Error('records offline'))
    renderPage()
    await waitFor(() => expect(errSpy).toHaveBeenCalled())
    errSpy.mockRestore()
  })

  it('paginates the records by 50', async () => {
    apiMocks.getMyAppDeliveries.mockResolvedValue({
      data: { deliveries, total: 60, offset: 0, limit: 50 },
    })
    renderPage()
    const pageTwo = await screen.findByTitle('2')
    await user.click(pageTwo)
    await waitFor(() => expect(lastRowsCall()).toEqual({ offset: 50, limit: 50 }))
  })

  it('goes back to the app list', async () => {
    renderPage()
    await user.click(await screen.findByText('返回列表'))
    expect(await screen.findByText('列表页标记')).toBeInTheDocument()
  })

  // APP-M5-02 briefing faces on the detail page.
  it('renders the brief preview with bound channels and no diagnosis', async () => {
    renderPage()
    expect(await screen.findByText(/Herald 日报/)).toBeInTheDocument()
    expect(screen.getByText('发送渠道：email:alice@example.com')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('diagnoses an unbound owner instead of listing channels', async () => {
    apiMocks.getMyAppBriefPreview.mockResolvedValue({
      // channels 缺省（omitempty 面）走 `?? []` 兜底臂。
      data: { ...briefBound, enabled: false, channels: undefined, diagnosis: 'owner "alice" binds no notification channel' },
    })
    renderPage()
    expect(await screen.findByText('owner "alice" binds no notification channel')).toBeInTheDocument()
    expect(screen.queryByText(/发送渠道/)).not.toBeInTheDocument()
  })

  it('shows the loading arm while the preview has not landed', async () => {
    apiMocks.getMyAppBriefPreview.mockReturnValue(new Promise(() => {}))
    renderPage()
    expect(await screen.findByText('加载中…')).toBeInTheDocument()
    // The switch stays disabled until the face lands.
    expect(screen.getByRole('switch')).toBeDisabled()
  })

  it('toggles the brief switch off through the api', async () => {
    const okSpy = vi.spyOn(message, 'success').mockImplementation(() => '' as never)
    renderPage()
    const sw = await screen.findByRole('switch')
    expect(sw).toBeEnabled()
    await user.click(sw)
    await waitFor(() => expect(apiMocks.setMyAppBrief).toHaveBeenCalledWith(appId, false))
    await waitFor(() => expect(okSpy).toHaveBeenCalledWith('简报已关闭'))
    okSpy.mockRestore()
  })

  it('toggles the brief switch on from a disabled face', async () => {
    const okSpy = vi.spyOn(message, 'success').mockImplementation(() => '' as never)
    apiMocks.getMyAppBriefPreview.mockResolvedValue({ data: { ...briefBound, enabled: false } })
    renderPage()
    await user.click(await screen.findByRole('switch'))
    await waitFor(() => expect(apiMocks.setMyAppBrief).toHaveBeenCalledWith(appId, true))
    await waitFor(() => expect(okSpy).toHaveBeenCalledWith('简报已开启'))
    okSpy.mockRestore()
  })

  it('surfaces a message when the preview fails to load', async () => {
    const errSpy = vi.spyOn(message, 'error').mockImplementation(() => '' as never)
    apiMocks.getMyAppBriefPreview.mockRejectedValue(new Error('preview offline'))
    renderPage()
    await waitFor(() => expect(errSpy).toHaveBeenCalledWith('preview offline'))
    errSpy.mockRestore()
  })

  it('surfaces a message when the toggle fails', async () => {
    const errSpy = vi.spyOn(message, 'error').mockImplementation(() => '' as never)
    apiMocks.setMyAppBrief.mockRejectedValue(new Error('toggle offline'))
    renderPage()
    await user.click(await screen.findByRole('switch'))
    await waitFor(() => expect(errSpy).toHaveBeenCalledWith('toggle offline'))
    errSpy.mockRestore()
  })
})
