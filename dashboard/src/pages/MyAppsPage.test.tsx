import { describe, it, expect, vi, beforeEach } from 'vitest'

const { navMock } = vi.hoisted(() => ({ navMock: vi.fn() }))
// MyAppsPage 直渲染不带 Router；统计详情跳转（APP-M4-03）用 mock 捕获。
vi.mock('react-router-dom', () => ({ useNavigate: () => navMock }))
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

vi.mock('../api', () => ({
  heraldApi: {
    getMyApps: vi.fn(),
    createMyApp: vi.fn(),
    getMyApp: vi.fn(),
    rotateMyAppSecret: vi.fn(),
    revokeMyAppSecret: vi.fn(),
  },
}))

import MyAppsPage from './MyAppsPage'
import { heraldApi } from '../api'

const apiMocks = vi.mocked(heraldApi)
const user = userEvent.setup()

// navigator.clipboard 是 getter-only，测试里用 defineProperty 换实现。
function stubClipboard(write: () => Promise<void>) {
  Object.defineProperty(navigator, 'clipboard', {
    value: { writeText: vi.fn(write) },
    configurable: true,
  })
}

const apps = [
  {
    app_id: 'her_aaaa1111aaaa1111', owner_username: 'alice', display_name: '订单服务通知',
    environment: 'prod', status: 'active', created_at: '2026-11-01T10:00:00Z',
    active_secrets: 2, deliveries: 12, events: 15,
    stats: { total: 5, delivered: 4, failed: 1, success_rate: 0.8 },
  },
  {
    app_id: 'her_bbbb2222bbbb2222', owner_username: 'alice', display_name: '灰度监控',
    environment: '', status: 'disabled', created_at: '2026-11-02T10:00:00Z',
    active_secrets: 0, deliveries: 0, events: 0,
    stats: { total: 0, delivered: 0, failed: 0, success_rate: null },
  },
]

const statsMeta = { window: '24h', since: '2026-12-05T16:00:00Z', until: '2026-12-06T16:00:00Z' }

// 两把活跃 key 并存：轮换上限与吊销二选一的场景。
const twoKeys = [
  { id: 's1', app_id: 'her_aaaa1111aaaa1111', summary: 'her_sk_7f3a••••', scopes: ['trigger'], status: 'active', created_at: '2026-11-01T10:00:00Z' },
  { id: 's2', app_id: 'her_aaaa1111aaaa1111', summary: 'her_sk_b1c9••••', scopes: ['trigger'], status: 'active', created_at: '2026-11-05T10:00:00Z' },
]

const detailA = {
  app: { app_id: 'her_aaaa1111aaaa1111', display_name: '订单服务通知', owner_username: 'alice', environment: 'prod', status: 'active', created_at: '2026-11-01T10:00:00Z' },
  secrets: twoKeys,
}

async function openDetailFirstApp() {
  const buttons = await screen.findAllByRole('button', { name: '详情' })
  await user.click(buttons[0])
  const drawer = await screen.findByRole('dialog')
  await within(drawer).findByText('her_sk_7f3a••••')
  return drawer
}

// antd 关闭动画保留隐藏 DOM 且 jsdom 观测不到「不可见」，关闭断言只认退场类。
async function expectLeaving(el: HTMLElement) {
  await waitFor(() => {
    expect(el.className).toMatch(/-leave/)
  })
}

describe('MyAppsPage', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    stubClipboard(() => Promise.resolve())
    apiMocks.getMyApps.mockResolvedValue({
      data: { apps, count: apps.length, stats_window: statsMeta },
    })
  })

  it('lists my apps with masked credential counts', async () => {
    render(<MyAppsPage />)
    expect(await screen.findByText('订单服务通知')).toBeInTheDocument()
    expect(screen.getByText('her_aaaa1111aaaa1111')).toBeInTheDocument()
    expect(screen.getByText('启用')).toBeInTheDocument()
    expect(screen.getByText('停用')).toBeInTheDocument()
    expect(screen.getByText('2 把活跃')).toBeInTheDocument()
    expect(screen.getByText('0 把活跃')).toBeInTheDocument()
    // 两行各一个详情入口。
    expect(screen.getAllByRole('button', { name: '详情' })).toHaveLength(2)
  })

  it('renders the windowed stats summary with the server range', async () => {
    render(<MyAppsPage />)
    // 时间范围用后端下发的字符串原样标注。
    expect(await screen.findByText('订单服务通知')).toBeInTheDocument()
    expect(screen.getByText(/2026-12-05T16:00:00Z ~ 2026-12-06T16:00:00Z/)).toBeInTheDocument()
    expect(screen.getByText('5 条 · 成功率 80.0%')).toBeInTheDocument()
    // 空数据是明确标注，不是空白。
    expect(screen.getByText('无投递')).toBeInTheDocument()
  })

  it('falls back to dashes when the backend omits stats', async () => {
    const bare = apps.map(({ stats, ...rest }) => rest)
    apiMocks.getMyApps.mockResolvedValue({
      data: {
        apps: [...bare, { ...bare[0], display_name: '在途应用', stats: { total: 1, delivered: 0, failed: 0, success_rate: null } }],
        count: 3,
      },
    })
    render(<MyAppsPage />)
    expect(await screen.findByText('在途应用')).toBeInTheDocument()
    // 有投递但没有终态：计数照常，成功率按 §6 答「无判定」而非 0%。
    expect(screen.getByText('1 条 · 成功率 —')).toBeInTheDocument()
    // 无 stats 字段的行回退破折号，subtitle 也不出现。
    expect(screen.getAllByText('—')).toHaveLength(2)
    expect(screen.queryByText(/投递统计窗口/)).not.toBeInTheDocument()
  })

  it('renders an empty credential table when the detail omits secrets', async () => {
    apiMocks.getMyApp.mockResolvedValue({ data: { app: detailA.app } })
    render(<MyAppsPage />)
    const buttons = await screen.findAllByRole('button', { name: '详情' })
    await user.click(buttons[0])
    const drawer = await screen.findByRole('dialog')
    await within(drawer).findByText('订单服务通知')
    expect(within(drawer).getAllByText('No data').length).toBeGreaterThan(0)
    expect(within(drawer).queryByText(/her_sk_.*••••/)).not.toBeInTheDocument()
  })

  it('closes the create modal on cancel without calling the api', async () => {
    render(<MyAppsPage />)
    await user.click(await screen.findByRole('button', { name: /创\s*建\s*应\s*用/ }))
    const dlg = await screen.findByRole('dialog')
    await user.click(within(dlg).getByRole('button', { name: /取\s*消/ }))
    await expectLeaving(dlg)
    expect(apiMocks.createMyApp).not.toHaveBeenCalled()
  })

  it('closes the detail drawer from the header button', async () => {
    apiMocks.getMyApp.mockResolvedValue({ data: detailA })
    render(<MyAppsPage />)
    const drawer = await openDetailFirstApp()
    // rc-motion 关闭动画在 jsdom 不收敛（抽屉不挂 -leave 到 section 节点），
    // 沿 RulesPage 的行为断言：onClose 复位状态，重开触发重新拉取。
    await user.click(within(drawer).getByRole('button', { name: 'Close' }))
    const buttons = await screen.findAllByRole('button', { name: '详情' })
    await user.click(buttons[0])
    await waitFor(() => expect(apiMocks.getMyApp).toHaveBeenCalledTimes(2))
  })

  it('reports a permission failure on the stats list', async () => {
    apiMocks.getMyApps.mockRejectedValue({ response: { status: 403, data: { message: 'permission denied' } } })
    render(<MyAppsPage />)
    expect(await screen.findByText('permission denied')).toBeInTheDocument()
  })

  it('renders an empty list when the response omits the apps field', async () => {
    apiMocks.getMyApps.mockResolvedValue({ data: {} })
    render(<MyAppsPage />)
    await screen.findByText('我的应用')
    expect((await screen.findAllByText('No data')).length).toBeGreaterThan(0)
    expect(screen.queryByText('订单服务通知')).not.toBeInTheDocument()
    // 空态也能发起创建。
    expect(screen.getByRole('button', { name: /创\s*建\s*应\s*用/ })).toBeInTheDocument()
  })

  it('reports a load failure', async () => {
    apiMocks.getMyApps.mockRejectedValue({ response: { data: { message: 'store down' } } })
    render(<MyAppsPage />)
    expect(await screen.findByText('store down')).toBeInTheDocument()
  })

  it('mints an app and shows the secret exactly once, then refreshes', async () => {
    apiMocks.createMyApp.mockResolvedValue({
      data: { info: { app_id: 'her_new1234new12345', display_name: 'CI 机器人' }, secret: 'her_sk_plain0000' },
    })
    render(<MyAppsPage />)
    await user.click(await screen.findByRole('button', { name: /创\s*建\s*应\s*用/ }))
    const dlg = await screen.findByRole('dialog')
    await user.type(within(dlg).getByPlaceholderText('订单服务通知'), 'CI 机器人')
    // 普通用户不填 owner：请求体只带 display_name。
    await user.click(within(dlg).getByRole('button', { name: /创\s*建/ }))
    expect(apiMocks.createMyApp).toHaveBeenCalledWith({ display_name: 'CI 机器人' })
    // 明文弹窗只出现完整 secret。
    expect(await screen.findByDisplayValue('her_sk_plain0000')).toBeInTheDocument()
    await waitFor(() => expect(apiMocks.getMyApps).toHaveBeenCalledTimes(2))

    await user.click(screen.getByRole('button', { name: /复\s*制/ }))
    expect(await screen.findByText('已复制到剪贴板')).toBeInTheDocument()

    const keyDialog = screen.getByDisplayValue('her_sk_plain0000').closest('[role="dialog"]') as HTMLElement
    await user.click(within(keyDialog).getByRole('button', { name: /保\s*存/ }))
    await expectLeaving(keyDialog)
  })

  it('passes an explicit owner through for admin provisioning', async () => {
    apiMocks.createMyApp.mockResolvedValue({
      data: { info: { app_id: 'her_bob5555bob555555', display_name: '代建' }, secret: 'her_sk_bob' },
    })
    render(<MyAppsPage />)
    await user.click(await screen.findByRole('button', { name: /创\s*建\s*应\s*用/ }))
    const dlg = await screen.findByRole('dialog')
    await user.type(within(dlg).getByPlaceholderText('订单服务通知'), '代建')
    await user.type(within(dlg).getByPlaceholderText('留空则归属当前登录账号'), 'bob')
    await user.click(within(dlg).getByRole('button', { name: /创\s*建/ }))
    expect(apiMocks.createMyApp).toHaveBeenCalledWith({ display_name: '代建', owner_username: 'bob' })
    await screen.findByDisplayValue('her_sk_bob')
  })

  it('keeps the create modal open on validation and api failures', async () => {
    render(<MyAppsPage />)
    await user.click(await screen.findByRole('button', { name: /创\s*建\s*应\s*用/ }))
    const dlg = await screen.findByRole('dialog')
    await user.click(within(dlg).getByRole('button', { name: /创\s*建/ }))
    expect(await screen.findByText('请输入应用名称')).toBeInTheDocument()

    apiMocks.createMyApp.mockRejectedValue({ response: { data: { message: 'owner_username is required' } } })
    await user.type(within(dlg).getByPlaceholderText('订单服务通知'), 'x')
    await user.click(within(dlg).getByRole('button', { name: /创\s*建/ }))
    expect(await screen.findByText('owner_username is required')).toBeInTheDocument()
    expect(dlg.className).not.toMatch(/-leave/)
  })

  it('shows only masked summaries in the detail drawer', async () => {
    apiMocks.getMyApp.mockResolvedValue({ data: detailA })
    render(<MyAppsPage />)
    const drawer = await openDetailFirstApp()
    // 历史凭证只有摘要，完整 secret 不出现在文档任何位置。
    expect(within(drawer).getAllByText(/her_sk_.*••••/).length).toBe(2)
    expect(screen.queryByText('her_sk_fullplaintext')).not.toBeInTheDocument()
    expect(within(drawer).getAllByRole('button', { name: /吊\s*销/ })).toHaveLength(2)
  })

  it('reports a detail load failure', async () => {
    apiMocks.getMyApp.mockRejectedValue({ response: { data: { message: 'not yours' } } })
    render(<MyAppsPage />)
    const buttons = await screen.findAllByRole('button', { name: '详情' })
    await user.click(buttons[0])
    expect(await screen.findByText('not yours')).toBeInTheDocument()
    expect(screen.queryByText('her_sk_7f3a••••')).not.toBeInTheDocument()
  })

  it('refuses a third credential when two keys already coexist', async () => {
    apiMocks.getMyApp.mockResolvedValue({ data: detailA })
    apiMocks.rotateMyAppSecret.mockRejectedValue({
      response: { data: { message: 'app already holds 2 active secrets: revoke one first' } },
    })
    render(<MyAppsPage />)
    const drawer = await openDetailFirstApp()
    await user.click(within(drawer).getByRole('button', { name: /轮\s*换\s*新\s*凭\s*证/ }))
    expect(await screen.findByText('app already holds 2 active secrets: revoke one first')).toBeInTheDocument()
    // 抽屉不关，两把 key 原样并存。
    expect(within(drawer).getAllByText('活跃').length).toBe(2)
  })

  it('rotates a credential and shows the new secret exactly once', async () => {
    apiMocks.getMyApp.mockResolvedValueOnce({ data: detailA }).mockResolvedValueOnce({
      data: {
        app: detailA.app,
        secrets: [
          ...twoKeys,
          { id: 's3', app_id: 'her_aaaa1111aaaa1111', summary: 'her_sk_new0••••', scopes: ['trigger'], status: 'active', created_at: '2026-11-06T10:00:00Z' },
        ],
      },
    })
    apiMocks.rotateMyAppSecret.mockResolvedValue({
      data: { info: { app_id: 'her_aaaa1111aaaa1111', display_name: '订单服务通知' }, secret: 'her_sk_rotated9999' },
    })
    render(<MyAppsPage />)
    const drawer = await openDetailFirstApp()
    await user.click(within(drawer).getByRole('button', { name: /轮\s*换\s*新\s*凭\s*证/ }))
    expect(apiMocks.rotateMyAppSecret).toHaveBeenCalledWith('her_aaaa1111aaaa1111')
    expect(await screen.findByDisplayValue('her_sk_rotated9999')).toBeInTheDocument()
    // 抽屉与列表都被刷新。
    await waitFor(() => expect(apiMocks.getMyApp).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(apiMocks.getMyApps).toHaveBeenCalledTimes(2))
    expect(within(drawer).getByText('her_sk_new0••••')).toBeInTheDocument()

    // 剪贴板失败：提示手动复制；默认 Cancel 键同样能关掉明文弹窗。
    stubClipboard(() => Promise.reject(new Error('denied')))
    await user.click(screen.getByRole('button', { name: /复\s*制/ }))
    expect(await screen.findByText('复制失败，请手动选择复制')).toBeInTheDocument()
    const keyDialog = screen.getByDisplayValue('her_sk_rotated9999').closest('[role="dialog"]') as HTMLElement
    await user.click(within(keyDialog).getByRole('button', { name: /cancel/i }))
    await expectLeaving(keyDialog)
  })

  it('revokes an active secret after confirm', async () => {
    apiMocks.getMyApp
      .mockResolvedValueOnce({ data: detailA })
      .mockResolvedValue({
        data: {
          app: detailA.app,
          secrets: [twoKeys[0], { ...twoKeys[1], status: 'revoked' }],
        },
      })
    apiMocks.revokeMyAppSecret.mockResolvedValue({ data: { code: 0 } })
    render(<MyAppsPage />)
    const drawer = await openDetailFirstApp()
    await user.click(within(drawer).getAllByRole('button', { name: /吊\s*销/ })[0])
    await user.click(await screen.findByRole('button', { name: /确\s*认\s*吊\s*销/ }))
    expect(apiMocks.revokeMyAppSecret).toHaveBeenCalledWith('her_aaaa1111aaaa1111', 's1')
    // 抽屉重取后第二把 key 原样、第一把翻已吊销；列表也刷新。
    await waitFor(() => expect(within(drawer).getAllByText('已吊销').length).toBe(1))
    await waitFor(() => expect(apiMocks.getMyApps).toHaveBeenCalledTimes(2))
  })

  it('reports a revoke failure and keeps the key active', async () => {
    apiMocks.getMyApp.mockResolvedValue({ data: detailA })
    apiMocks.revokeMyAppSecret.mockRejectedValue(new Error('network down'))
    render(<MyAppsPage />)
    const drawer = await openDetailFirstApp()
    await user.click(within(drawer).getAllByRole('button', { name: /吊\s*销/ })[0])
    await user.click(await screen.findByRole('button', { name: /确\s*认\s*吊\s*销/ }))
    expect(await screen.findByText('network down')).toBeInTheDocument()
    expect(within(drawer).getAllByText('活跃').length).toBe(2)
    expect(apiMocks.getMyApp).toHaveBeenCalledTimes(1)
  })

  it('navigates to the stats detail page from the row action', async () => {
    render(<MyAppsPage />)
    const buttons = await screen.findAllByRole('button', { name: '统计' })
    expect(buttons).toHaveLength(apps.length)
    await user.click(buttons[0])
    expect(navMock).toHaveBeenCalledWith('/my-apps/her_aaaa1111aaaa1111')
  })
})
