import { useEffect, useState } from 'react'
import { useNavigate, useParams } from 'react-router-dom'
import { Alert, Button, Card, Col, Row, Segmented, Select, Space, Switch, Table, Tag, Typography, message } from 'antd'
import { ArrowLeftOutlined } from '@ant-design/icons'
import { heraldApi } from '../api'
import { errMsg } from './ApiKeysPage'

// 详情页（APP-M4-03）：24 小时／7 天两个窗口的概览——KPI、按渠道堆叠的
// 投递趋势、失败 TOP——以及带过滤条件的投递记录。图表分段与失败排行
// 的点击都把过滤条件写进投递记录的查询；窗口语义执行 APP-M3-00：24h
// 视图带前窗环比，7d 视图仅趋势。
const TREND_COLORS = ['#2f5788', '#5b7ea6', '#93b0cc', '#b3785c', '#7a9e7e']
const PAGE_SIZE = 50
const DAY_SECS = 86400
const HOUR_SECS = 3600

function deltaTxt(cur: number, prev: number) {
  const d = cur - prev
  return (d >= 0 ? '+' : '') + d
}

export default function AppDetailPage() {
  const { appId } = useParams()
  const id = appId as string
  const navigate = useNavigate()
  const [detail, setDetail] = useState<any>(null)
  const [detailErr, setDetailErr] = useState('')
  const [win, setWin] = useState('24h')
  const [stats, setStats] = useState<any>(null)
  const [statsErr, setStatsErr] = useState('')
  // 渠道下拉的选项来自统计的渠道堆叠数据，两处同源，不需要单独的接口。
  const [provOptions, setProvOptions] = useState<string[]>([])
  const [rows, setRows] = useState<any[]>([])
  const [rowTotal, setRowTotal] = useState(0)
  const [rowsLoading, setRowsLoading] = useState(false)
  const [fStatus, setFStatus] = useState('')
  const [fProv, setFProv] = useState('')
  const [fSince, setFSince] = useState('')
  const [fUntil, setFUntil] = useState('')
  const [page, setPage] = useState(1)
  // 简报脸（APP-M5-02）：开关状态 + 最近闭窗的渲染文本 + 绑定诊断，
  // 一次预览拉取全带上；切换开关只改 enabled，不重拉文本。
  const [briefFace, setBriefFace] = useState<any>(null)

  useEffect(() => {
    fetchDetail(id)
    fetchBrief(id)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
  // 窗口切换即重拉统计；挂载时本 effect 也跑首拉，不重复挂两份。
  // eslint-disable-next-line react-hooks/exhaustive-deps
  useEffect(() => { fetchStats(id, win) }, [win])
  // eslint-disable-next-line react-hooks/exhaustive-deps
  useEffect(() => { fetchRows(id) }, [fStatus, fProv, fSince, fUntil, page])

  async function fetchDetail(appId: string) {
    try {
      const res: any = await heraldApi.getMyApp(appId)
      setDetail(res.data.app)
      setDetailErr('')
    } catch (err: any) {
      setDetailErr(errMsg(err, '加载应用详情失败'))
    }
  }

  async function fetchStats(appId: string, window: string) {
    try {
      const res: any = await heraldApi.getMyAppStats(appId, window)
      setStats(res.data)
      setProvOptions(Object.keys(res.data.trend.total).sort())
      setStatsErr('')
    } catch (err: any) {
      setStatsErr(errMsg(err, '加载统计数据失败'))
    }
  }

  async function fetchRows(appId: string) {
    setRowsLoading(true)
    try {
      const params: any = { offset: (page - 1) * PAGE_SIZE, limit: PAGE_SIZE }
      if (fStatus !== '') params.status = fStatus
      if (fProv !== '') params.provider = fProv
      if (fSince !== '') params.since = fSince
      if (fUntil !== '') params.until = fUntil
      const res: any = await heraldApi.getMyAppDeliveries(appId, params)
      setRows(res.data.deliveries)
      setRowTotal(res.data.total)
    } catch (err: any) {
      message.error(errMsg(err, '加载投递记录失败'))
    } finally {
      setRowsLoading(false)
    }
  }

  // 简报预览只渲染：拉取的是最近闭窗的文本与绑定诊断，不发也不占发送台账。
  async function fetchBrief(appId: string) {
    try {
      const res: any = await heraldApi.getMyAppBriefPreview(appId)
      setBriefFace(res.data)
    } catch (err: any) {
      message.error(errMsg(err, '加载简报预览失败'))
    }
  }

  async function toggleBrief(checked: boolean) {
    try {
      const res: any = await heraldApi.setMyAppBrief(id, checked)
      // 开关在预览落地前是禁用的，走到这里 briefFace 必已存在。
      setBriefFace((f: any) => ({ ...f, enabled: res.data.enabled }))
      message.success(checked ? '简报已开启' : '简报已关闭')
    } catch (err: any) {
      message.error(errMsg(err, '切换简报开关失败'))
    }
  }

  // 图表分段与失败排行的跳转入口：过滤条件写进投递记录查询，翻页归位。
  function jumpTo(provider: string, status: string, since: string, until: string) {
    setFProv(provider)
    setFStatus(status)
    setFSince(since)
    setFUntil(until)
    setPage(1)
  }

  const rowColumns = [
    {
      title: '时间', dataIndex: 'created_at', key: 'created_at',
      render: (v: string) => new Date(v).toLocaleString(),
    },
    { title: '渠道', dataIndex: 'provider', key: 'provider' },
    {
      title: '状态', dataIndex: 'status', key: 'status',
      render: (s: string) =>
        s === 'delivered' ? (
          <Tag color="green">已送达</Tag>
        ) : (s === 'failed' || s === 'dead') ? (
          <Tag color="red">{s === 'failed' ? '失败' : '死信'}</Tag>
        ) : (
          <Tag color="blue">投递中</Tag>
        ),
    },
    { title: '品类', dataIndex: 'category', key: 'category' },
    { title: '受众', dataIndex: 'audience_id', key: 'audience_id' },
    { title: '重试', dataIndex: 'retry_count', key: 'retry_count' },
    {
      title: '最后错误', dataIndex: 'last_error', key: 'last_error', ellipsis: true,
      render: (v: string) => v || '—',
    },
  ]

  return (
    <div>
      {detailErr && (
        <Alert type="error" showIcon style={{ marginBottom: 16 }} message={detailErr} />
      )}
      {detail && (
        <div style={{ display: 'flex', justifyContent: 'space-between', marginBottom: 16 }}>
          <div>
            <Typography.Title level={4} style={{ marginBottom: 4 }}>
              {detail.display_name}
              {detail.status === 'enabled' ? (
                <Tag color="green" style={{ marginLeft: 8 }}>启用</Tag>
              ) : (
                <Tag style={{ marginLeft: 8 }}>停用</Tag>
              )}
            </Typography.Title>
            <Space size={4}>
              <Typography.Text type="secondary" code>{detail.app_id}</Typography.Text>
              <Typography.Text type="secondary">
                · owner {detail.owner_username} · 创建于 {new Date(detail.created_at).toLocaleString()}
              </Typography.Text>
            </Space>
          </div>
          <Space>
            <Button icon={<ArrowLeftOutlined />} onClick={() => navigate('/my-apps')}>返回列表</Button>
            <Segmented
              value={win}
              onChange={(v) => setWin(v as string)}
              options={[{ label: '24 小时', value: '24h' }, { label: '7 天', value: '7d' }]}
            />
          </Space>
        </div>
      )}
      {statsErr && (
        <Alert type="error" showIcon style={{ marginBottom: 16 }} message={statsErr} />
      )}
      {stats && (
        <>
          <Row gutter={48} style={{ marginBottom: 16 }}>
            <Col>
              <Typography.Text type="secondary">发送</Typography.Text>
              <div style={{ fontSize: 26 }}>{stats.current.total}</div>
              {stats.previous ? (
                <Typography.Text type="secondary">
                  {deltaTxt(stats.current.total, stats.previous.total)} vs 前 24 小时
                </Typography.Text>
              ) : (
                <Typography.Text type="secondary">7 天视图仅展示趋势，不做环比</Typography.Text>
              )}
            </Col>
            <Col>
              <Typography.Text type="secondary">成功率</Typography.Text>
              <div style={{ fontSize: 26 }}>
                {stats.current.success_rate == null
                  ? '—'
                  : (stats.current.success_rate * 100).toFixed(1) + '%'}
              </div>
              <Typography.Text type="secondary">
                {stats.window} · {stats.since} ~ {stats.until}
              </Typography.Text>
            </Col>
            <Col>
              <Typography.Text type="secondary">失败</Typography.Text>
              <div style={{ fontSize: 26 }}>
                {stats.current.by_status.failed + stats.current.by_status.dead}
              </div>
              {stats.previous && (
                <Typography.Text type="secondary">
                  {deltaTxt(
                    stats.current.by_status.failed + stats.current.by_status.dead,
                    stats.previous.by_status.failed + stats.previous.by_status.dead,
                  )}{' '}vs 前 24 小时
                </Typography.Text>
              )}
            </Col>
          </Row>
          <Row gutter={16}>
            <Col span={14}>
              <Card title="投递趋势（按渠道堆叠）" size="small">
                {Object.keys(stats.trend.total).length === 0 ? (
                  <Typography.Text type="secondary">窗口内无投递</Typography.Text>
                ) : (
                  <>
                    <div style={{ display: 'flex', alignItems: 'flex-end', gap: 4, height: 136 }}>
                      {stats.trend.ts.map((ts: number, i: number) => (
                        <div
                          key={ts}
                          style={{ display: 'flex', flexDirection: 'column', justifyContent: 'flex-end', height: 128, width: 22 }}
                        >
                          {Object.keys(stats.trend.total).map((p: string) =>
                            stats.trend.total[p][i] > 0 ? (
                              <div
                                key={p}
                                title={`${p} · ${stats.trend.total[p][i]} 条，点击按该渠道与时段过滤投递记录`}
                                onClick={() =>
                                  jumpTo(
                                    p,
                                    '',
                                    new Date(ts * 1000).toISOString(),
                                    new Date((ts + (stats.bucket === 'day' ? DAY_SECS : HOUR_SECS)) * 1000).toISOString(),
                                  )
                                }
                                style={{
                                  height: Math.max(
                                    4,
                                    Math.round((stats.trend.total[p][i] / maxOf(stats.trend.total)) * 120),
                                  ),
                                  background: TREND_COLORS[Object.keys(stats.trend.total).sort().indexOf(p) % TREND_COLORS.length],
                                  cursor: 'pointer',
                                  marginBottom: 1,
                                }}
                              />
                            ) : null,
                          )}
                        </div>
                      ))}
                    </div>
                    <div style={{ marginTop: 8, display: 'flex', gap: 12 }}>
                      {Object.keys(stats.trend.total).sort().map((p: string) => (
                        <span key={p} style={{ fontSize: 12 }}>
                          <i style={{ background: TREND_COLORS[Object.keys(stats.trend.total).sort().indexOf(p) % TREND_COLORS.length], display: 'inline-block', width: 10, height: 10, marginRight: 4 }} />
                          {p}
                        </span>
                      ))}
                    </div>
                  </>
                )}
              </Card>
            </Col>
            <Col span={10}>
              <Card title="失败 TOP" size="small">
                {stats.failure_top.length === 0 ? (
                  <Typography.Text type="secondary">窗口内无失败投递</Typography.Text>
                ) : (
                  stats.failure_top.map((r: any) => (
                    <div key={r.provider} style={{ display: 'flex', alignItems: 'center', gap: 8, marginBottom: 6 }}>
                      <span style={{ width: 96 }}>{r.provider}</span>
                      <div style={{ flex: 1, background: '#f0f0f0', height: 10 }}>
                        <div
                          style={{
                            width: `${(r.count / stats.failure_top[0].count) * 100}%`,
                            background: '#cf1322',
                            height: 10,
                          }}
                        />
                      </div>
                      <span style={{ width: 32, textAlign: 'right' }}>{r.count}</span>
                    </div>
                  ))
                )}
                <Button size="small" type="link" onClick={() => jumpTo('', 'failed', '', '')}>
                  全部失败 →
                </Button>
                <Typography.Paragraph type="secondary" style={{ marginBottom: 0, fontSize: 12 }}>
                  口径：送达 = 渠道方终态确认，非「发出」（APP-M3-00）。
                </Typography.Paragraph>
              </Card>
            </Col>
          </Row>
          <Card
            title="统计简报"
            size="small"
            style={{ marginTop: 16 }}
            extra={
              <Space size={8}>
                <Typography.Text type="secondary">简报开关</Typography.Text>
                <Switch
                  checked={!!briefFace?.enabled}
                  disabled={!briefFace}
                  onChange={(v) => toggleBrief(v as boolean)}
                />
              </Space>
            }
          >
            {briefFace ? (
              <>
                {briefFace.diagnosis ? (
                  <Alert type="warning" showIcon style={{ marginBottom: 12 }} message={briefFace.diagnosis} />
                ) : null}
                <pre style={{ margin: 0, whiteSpace: 'pre-wrap', fontFamily: 'inherit' }}>{briefFace.text}</pre>
                {(briefFace.channels ?? []).length > 0 && (
                  <Typography.Paragraph type="secondary" style={{ marginBottom: 0, marginTop: 8, fontSize: 12 }}>
                    发送渠道：{briefFace.channels.join('、')}
                  </Typography.Paragraph>
                )}
              </>
            ) : (
              <Typography.Text type="secondary">加载中…</Typography.Text>
            )}
            <Typography.Paragraph type="secondary" style={{ margin: '8px 0 0', fontSize: 12 }}>
              预览为最近一个已关闭窗口的渲染结果，只渲染不发送；开关下一个简报周期生效。
            </Typography.Paragraph>
          </Card>
          <Card title="投递记录" size="small" style={{ marginTop: 16 }}>
            <Space style={{ marginBottom: 12 }}>
              <Select
                value={fStatus}
                style={{ width: 140 }}
                onChange={(v) => { setFStatus(v); setPage(1) }}
                options={[
                  { value: '', label: '全部状态' },
                  { value: 'delivered', label: '已送达' },
                  { value: 'failed', label: '失败' },
                  { value: 'dead', label: '死信' },
                  { value: 'delivering', label: '投递中' },
                ]}
              />
              <Select
                value={fProv}
                style={{ width: 140 }}
                onChange={(v) => { setFProv(v); setPage(1) }}
                options={[{ value: '', label: '全部渠道' }, ...provOptions.map((p) => ({ value: p, label: p }))]}
              />
              <Button onClick={() => jumpTo('', '', '', '')}>清除过滤</Button>
            </Space>
            <Table
              rowKey="id"
              size="small"
              columns={rowColumns as any}
              dataSource={rows}
              loading={rowsLoading}
              pagination={{
                current: page,
                pageSize: PAGE_SIZE,
                total: rowTotal,
                showSizeChanger: false,
                onChange: (p: number) => setPage(p),
              }}
            />
          </Card>
        </>
      )}
    </div>
  )
}

// 堆叠图的统一量尺：全渠道全桶的最大值，空数据不会走到这里（上面有
// 无投递分支），给个 1 的下限避免除零。
function maxOf(total: Record<string, number[]>) {
  let max = 1
  for (const p of Object.keys(total)) {
    for (const v of total[p]) {
      if (v > max) max = v
    }
  }
  return max
}
