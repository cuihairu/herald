import { useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  Table, Button, Typography, Modal, Form, Input, Space, Popconfirm,
  message, Tag, Alert, Drawer, Descriptions,
} from 'antd'
import { PlusOutlined, DeleteOutlined, CopyOutlined, SyncOutlined } from '@ant-design/icons'
import { heraldApi } from '../api'
import { errMsg, copyText } from './ApiKeysPage'

// 完整 secret 只在创建/轮换成功的弹窗里出现一次：state 只存明文串与
// 所属 app id 两个非空即展示的字段，关闭即清空，历史凭证永远只有 store
// 返回的掩码摘要。
export default function MyAppsPage() {
  const navigate = useNavigate()
  const [apps, setApps] = useState<any[]>([])
  // 列表统计的窗口说明（APP-M4-02）：时间范围由后端下发，前端只渲染。
  const [statsMeta, setStatsMeta] = useState<any>(null)
  const [loading, setLoading] = useState(false)
  const [creating, setCreating] = useState(false)
  const [saving, setSaving] = useState(false)
  const [plainSecret, setPlainSecret] = useState('')
  const [plainAppId, setPlainAppId] = useState('')
  const [detailId, setDetailId] = useState('')
  const [detail, setDetail] = useState<{ app: any; secrets: any[] } | null>(null)
  const [detailLoading, setDetailLoading] = useState(false)
  const [form] = Form.useForm()

  useEffect(() => {
    fetchApps()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  async function fetchApps() {
    setLoading(true)
    try {
      const res: any = await heraldApi.getMyApps({ stats_window: '24h' })
      setApps(res.data.apps || [])
      setStatsMeta(res.data.stats_window || null)
    } catch (err: any) {
      message.error(errMsg(err, '加载应用列表失败'))
    } finally {
      setLoading(false)
    }
  }

  async function openDetail(appId: string) {
    setDetailId(appId)
    setDetailLoading(true)
    try {
      const res: any = await heraldApi.getMyApp(appId)
      setDetail({ app: res.data.app, secrets: res.data.secrets || [] })
    } catch (err: any) {
      message.error(errMsg(err, '加载应用详情失败'))
    } finally {
      setDetailLoading(false)
    }
  }

  // 详情开着时的轮换/吊销要同时刷新抽屉和列表，两处读数都来自同一 store。
  async function refreshDetail(appId: string) {
    await fetchApps()
    await openDetail(appId)
  }

  async function handleCreate() {
    let values: any
    try {
      values = await form.validateFields()
    } catch {
      return // 客户端校验失败：表单内已展示错误
    }
    setSaving(true)
    try {
      const body: any = { display_name: values.display_name }
      if (values.owner_username) body.owner_username = values.owner_username
      const res: any = await heraldApi.createMyApp(body)
      setCreating(false)
      setPlainAppId(res.data.info.app_id)
      setPlainSecret(res.data.secret)
      await fetchApps()
    } catch (err: any) {
      message.error(errMsg(err, '创建失败'))
    } finally {
      setSaving(false)
    }
  }

  // 轮换/吊销的入参由渲染处绑定（按钮只出现在抽屉已打开的分支里），
  // 处理函数本身不再读可空 state，也就没有不可达的守卫分支。
  async function handleRotate(appId: string) {
    try {
      const res: any = await heraldApi.rotateMyAppSecret(appId)
      setPlainAppId(appId)
      setPlainSecret(res.data.secret)
      await refreshDetail(appId)
    } catch (err: any) {
      message.error(errMsg(err, '轮换失败'))
    }
  }

  async function handleRevoke(appId: string, sid: string) {
    try {
      await heraldApi.revokeMyAppSecret(appId, sid)
      message.success('已吊销')
      await refreshDetail(appId)
    } catch (err: any) {
      message.error(errMsg(err, '吊销失败'))
    }
  }

  async function handleCopy() {
    if (await copyText(plainSecret)) {
      message.success('已复制到剪贴板')
    } else {
      message.error('复制失败，请手动选择复制')
    }
  }

  const columns = [
    {
      title: '应用', dataIndex: 'display_name', key: 'display_name',
      render: (v: string, row: any) => (
        <>
          <div>{v}</div>
          <Typography.Text type="secondary" code style={{ fontSize: 12 }}>{row.app_id}</Typography.Text>
        </>
      ),
    },
    {
      title: 'Owner', dataIndex: 'owner_username', key: 'owner_username',
    },
    {
      title: '状态', dataIndex: 'status', key: 'status',
      render: (s: string) =>
        s === 'active' ? <Tag color="green">启用</Tag> : <Tag>停用</Tag>,
    },
    {
      title: '凭证', dataIndex: 'active_secrets', key: 'active_secrets',
      render: (n: number) => `${n} 把活跃`,
    },
    {
      title: '近 24 小时', key: 'stats',
      render: (_: any, row: any) => {
        const st = row.stats
        // 空数据是明确状态：窗口内无投递要写出来，而不是静默空白。
        if (!st || st.total === 0) {
          return <Typography.Text type="secondary">{st ? '无投递' : '—'}</Typography.Text>
        }
        const rate = st.success_rate == null ? '—' : (st.success_rate * 100).toFixed(1) + '%'
        return `${st.total} 条 · 成功率 ${rate}`
      },
    },
    {
      title: '创建时间', dataIndex: 'created_at', key: 'created_at',
      render: (v: string) => new Date(v).toLocaleString(),
    },
    {
      title: '操作', key: 'actions',
      render: (_: any, row: any) => (
        <>
          <Button size="small" type="link" onClick={() => openDetail(row.app_id)}>详情</Button>
          {/* 统计详情（APP-M4-03）：趋势与失败排行在独立详情页 */}
          <Button size="small" type="link" onClick={() => navigate(`/my-apps/${row.app_id}`)}>统计</Button>
        </>
      ),
    },
  ]

  const secretColumns = [
    { title: '摘要', dataIndex: 'summary', key: 'summary', render: (v: string) => <Typography.Text code>{v}</Typography.Text> },
    {
      title: '状态', dataIndex: 'status', key: 'status',
      render: (s: string) =>
        s === 'active' ? <Tag color="green">活跃</Tag> : <Tag color="red">已吊销</Tag>,
    },
    {
      title: '创建时间', dataIndex: 'created_at', key: 'created_at',
      render: (v: string) => new Date(v).toLocaleString(),
    },
    {
      title: '操作', key: 'actions',
      render: (_: any, s: any) =>
        s.status === 'active' ? (
          <Popconfirm
            title="吊销后使用该凭证的调用会立即 401，确认吊销？"
            okText="确认吊销"
            cancelText="取消"
            onConfirm={() => handleRevoke(s.app_id, s.id)}
          >
            <Button size="small" danger icon={<DeleteOutlined />}>吊销</Button>
          </Popconfirm>
        ) : null,
    },
  ]

  return (
    <div>
      <Typography.Title level={4}>我的应用</Typography.Title>
      <Typography.Paragraph type="secondary">
        集成应用的凭证管理：完整 secret 仅在创建或轮换成功时展示一次，列表与历史只保留掩码摘要。
      </Typography.Paragraph>
      {statsMeta && (
        <Typography.Paragraph type="secondary" style={{ marginTop: -8 }}>
          投递统计窗口（{statsMeta.window}）：{statsMeta.since} ~ {statsMeta.until}，窗口内无投递的行会标注「无投递」。
        </Typography.Paragraph>
      )}
      <Button
        type="primary"
        icon={<PlusOutlined />}
        style={{ marginBottom: 16 }}
        onClick={() => {
          form.resetFields()
          setCreating(true)
        }}
      >
        创建应用
      </Button>
      <Table
        rowKey="app_id"
        columns={columns as any}
        dataSource={apps}
        loading={loading}
        scroll={{ x: 'max-content' }}
        pagination={false}
      />

      <Modal
        title="创建应用"
        open={creating}
        onOk={handleCreate}
        onCancel={() => setCreating(false)}
        okText="创建"
        cancelText="取消"
        confirmLoading={saving}
        destroyOnHidden
      >
        <Form form={form} layout="vertical">
          <Form.Item
            name="display_name" label="应用名称"
            rules={[{ required: true, message: '请输入应用名称' }]}
          >
            <Input placeholder="订单服务通知" />
          </Form.Item>
          <Form.Item
            name="owner_username" label="Owner（可选）"
            tooltip="管理员可为其他账号代建应用；普通用户创建的应用归属自己，无需填写"
          >
            <Input placeholder="留空则归属当前登录账号" />
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        title="凭证已生成"
        open={plainSecret !== ''}
        onOk={() => setPlainSecret('')}
        onCancel={() => setPlainSecret('')}
        okText="我已保存"
        destroyOnHidden
      >
        <Alert
          type="warning"
          showIcon
          message={`完整 secret 仅此一次展示（${plainAppId}），关闭后无法再次查看`}
          style={{ marginBottom: 12 }}
        />
        <Space.Compact style={{ width: '100%' }}>
          <Input readOnly value={plainSecret} />
          <Button icon={<CopyOutlined />} onClick={handleCopy}>复制</Button>
        </Space.Compact>
      </Modal>

      <Drawer
        title={detail?.app?.display_name || '应用详情'}
        open={detailId !== ''}
        onClose={() => {
          setDetailId('')
          setDetail(null)
        }}
        size={640}
      >
        {detail && (
          <>
            <Descriptions size="small" column={1} style={{ marginBottom: 16 }}>
              <Descriptions.Item label="AppID">
                <Typography.Text code>{detail.app.app_id}</Typography.Text>
              </Descriptions.Item>
              <Descriptions.Item label="Owner">{detail.app.owner_username}</Descriptions.Item>
              <Descriptions.Item label="创建时间">
                {new Date(detail.app.created_at).toLocaleString()}
              </Descriptions.Item>
            </Descriptions>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 8 }}>
              <Typography.Text strong>凭证历史（仅摘要）</Typography.Text>
              <Button
                size="small"
                icon={<SyncOutlined />}
                onClick={() => handleRotate(detail.app.app_id)}
              >
                轮换新凭证
              </Button>
            </div>
            <Table
              rowKey="id"
              size="small"
              columns={secretColumns as any}
              dataSource={detail.secrets}
              loading={detailLoading}
              pagination={false}
            />
          </>
        )}
      </Drawer>
    </div>
  )
}
