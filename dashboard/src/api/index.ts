import axios from 'axios'

// 导出实例作为测试 seam：单测通过自定义 adapter 走真实的拦截器链路，
// 而不是 mock 掉 axios 本身（externalized CJS 模块的 vi.mock 不可靠）。
export const api = axios.create({
  baseURL: '/api/v1',
  timeout: 10000,
})

api.interceptors.request.use((config) => {
  const token = localStorage.getItem('herald_token')
  if (token) {
    config.headers['Authorization'] = `Bearer ${token}`
  }
  return config
})

api.interceptors.response.use(
  (res) => res.data,
  (err) => {
    console.error('API Error:', err)
    return Promise.reject(err)
  }
)

export const heraldApi = {
  getStatus: () => api.get('/status') as any,
  getOverview: () => api.get('/overview') as any,
  getMetricsHistory: (window: string) => api.get('/metrics/history', { params: { window } }) as any,
  getLogsTimeseries: (window: string) => api.get('/logs/timeseries', { params: { window } }) as any,
  getProviders: () => api.get('/providers') as any,
  getWorkers: () => api.get('/workers') as any,
  getQueue: () => api.get('/queue') as any,
  enableProvider: (name: string) => api.post(`/providers/${name}/enable`) as any,
  disableProvider: (name: string) => api.post(`/providers/${name}/disable`) as any,
  sendNotify: (data: any) => api.post('/notify', data) as any,
  getLogs: (params: any) => api.get('/logs', { params }) as any,
  getLogsStats: () => api.get('/logs/stats') as any,
  getProviderConfig: (name: string) => api.get(`/config/${name}`) as any,
  updateProviderConfig: (name: string, data: any) => api.put(`/config/${name}`, data) as any,
  login: (data: { username: string; password: string }) => api.post('/auth/login', data) as any,
  getRules: () => api.get('/rules') as any,
  getRule: (id: string) => api.get(`/rules/${id}`) as any,
  createRule: (data: any) => api.post('/rules', data) as any,
  updateRule: (id: string, data: any) => api.put(`/rules/${id}`, data) as any,
  deleteRule: (id: string) => api.delete(`/rules/${id}`) as any,
  getGroups: () => api.get('/groups') as any,
  getGroup: (id: string) => api.get(`/groups/${id}`) as any,
  createGroup: (data: any) => api.post('/groups', data) as any,
  updateGroup: (id: string, data: any) => api.put(`/groups/${id}`, data) as any,
  deleteGroup: (id: string) => api.delete(`/groups/${id}`) as any,
  getRosters: () => api.get('/rosters') as any,
  getRoster: (id: string) => api.get(`/rosters/${id}`) as any,
  createRoster: (data: any) => api.post('/rosters', data) as any,
  updateRoster: (id: string, data: any) => api.put(`/rosters/${id}`, data) as any,
  deleteRoster: (id: string) => api.delete(`/rosters/${id}`) as any,
  getIncidents: (params: any) => api.get('/incidents', { params }) as any,
  getIncident: (id: string) => api.get(`/incidents/${id}`) as any,
  getAlert: (id: string) => api.get(`/alerts/${id}`) as any,
  ackAlert: (id: string, data: any) => api.post(`/alerts/${id}/ack`, data) as any,
  // API Keys 管理
  getKeys: () => api.get('/keys') as any,
  createKey: (data: { name: string }) => api.post('/keys', data) as any,
  revokeKey: (id: string) => api.delete(`/keys/${id}`) as any,
  // 设置
  changePassword: (data: { old_password: string; new_password: string }) =>
    api.post('/auth/password', data) as any,
  // 受众管理
  getAudiences: () => api.get('/audiences') as any,
  getAudienceSurfaces: (id: string) => api.get(`/audiences/${id}/surfaces`) as any,
  getAudienceRelations: (id: string) => api.get(`/audiences/${id}/relations`) as any,
  // RSS feeds
  getFeeds: () => api.get('/feeds') as any,
  // 模板
  getTemplates: () => api.get('/templates') as any,
  createTemplate: (data: any) => api.post('/templates/create', data) as any,
  deleteTemplate: (id: string) => api.delete(`/templates/${id}`) as any,
  // Apps 集成命名空间
  getApps: () => api.get('/apps') as any,
  // Console 我的应用（owner 隔离，dashboard JWT；APP-M4-04）
  getMyApps: (params?: any) => api.get('/console/apps', { params }) as any,
  createMyApp: (data: { display_name: string; owner_username?: string }) =>
    api.post('/console/apps', data) as any,
  getMyApp: (id: string) => api.get(`/console/apps/${id}`) as any,
  rotateMyAppSecret: (id: string) => api.post(`/console/apps/${id}/secrets`) as any,
  revokeMyAppSecret: (id: string, sid: string) =>
    api.delete(`/console/apps/${id}/secrets/${sid}`) as any,
  // 详情页统计与投递记录（owner 隔离脸；APP-M4-03）
  getMyAppStats: (id: string, window: string) =>
    api.get(`/console/apps/${id}/stats`, { params: { window } }) as any,
  getMyAppDeliveries: (id: string, params?: any) =>
    api.get(`/console/apps/${id}/deliveries`, { params }) as any,
  // 简报开关与预览（owner 隔离脸；APP-M5-02）
  setMyAppBrief: (id: string, enabled: boolean) =>
    api.post(`/console/apps/${id}/brief`, { enabled }) as any,
  getMyAppBriefPreview: (id: string) =>
    api.get(`/console/apps/${id}/brief/preview`) as any,
}
