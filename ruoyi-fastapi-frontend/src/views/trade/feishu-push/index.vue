<template>
  <div class="app-container push-config-page">
    <el-tabs v-model="activeTab" type="border-card" @tab-change="onTabChange">
      <!-- Tab 1: Bark 推送 -->
      <el-tab-pane label="Bark 推送" name="bark">
        <el-alert
          title="Bark 智能推送按三地交易日历每 5 分钟轮询：自动推送盘前战报（隔夜/跨周末舆情 + 开盘推荐）、收盘复盘（收盘总结 + 盘中舆情）以及持仓/自选 P0 高危与逻辑证伪实时告警；非交易日自动静默。"
          type="info"
          show-icon
          :closable="false"
          class="mb16"
        />

        <el-alert
          v-if="barkError"
          type="warning"
          show-icon
          :closable="false"
          class="mb16"
          :title="`Bark 配置加载失败：${barkError}`"
        >
          <template #default>
            <el-button link type="primary" size="small" @click="loadBark">重试</el-button>
          </template>
        </el-alert>

        <el-alert
          v-if="barkLastError"
          type="error"
          show-icon
          :closable="false"
          class="mb16"
          :title="`最近一次推送异常：${barkLastError}`"
        />

        <el-form
          ref="barkFormRef"
          :model="barkForm"
          :rules="barkRules"
          label-width="175px"
          class="push-form"
          v-loading="barkLoading"
        >
          <el-form-item label="启用 Bark 推送">
            <el-switch v-model="barkForm.enabled" />
          </el-form-item>

          <el-form-item label="Bark 服务地址" prop="serverUrl">
            <el-input
              v-model.trim="barkForm.serverUrl"
              placeholder="https://api.day.app"
              autocomplete="off"
            />
          </el-form-item>

          <el-form-item label="Device Key" prop="deviceKey">
            <el-input
              v-model.trim="barkForm.deviceKey"
              type="password"
              show-password
              autocomplete="new-password"
              placeholder="请输入 Bark Device Key（留空或保持 **** 不修改现有密钥）"
            />
            <div class="field-hint">
              <el-tag v-if="barkDeviceKeyConfigured" size="small" type="success" effect="plain" class="mr6">已配置密钥</el-tag>
              <span>留空或保持 <code>****</code> 不修改现有密钥；密钥在服务端加密存储。</span>
            </div>
          </el-form-item>

          <el-form-item label="订阅市场" prop="markets">
            <el-checkbox-group v-model="barkForm.markets">
              <el-checkbox value="CN">A股 (CN)</el-checkbox>
              <el-checkbox value="HK">港股 (HK)</el-checkbox>
              <el-checkbox value="US">美股 (US)</el-checkbox>
            </el-checkbox-group>
          </el-form-item>

          <el-divider content-position="left">推送场景开关</el-divider>

          <el-form-item label="盘前战报">
            <el-switch v-model="barkForm.enablePremarket" />
            <span class="switch-desc">开盘前推送隔夜/跨周末舆情总结与开盘推荐</span>
          </el-form-item>

          <el-form-item label="收盘复盘">
            <el-switch v-model="barkForm.enableCloseReview" />
            <span class="switch-desc">收盘后推送当日行情复盘与盘中舆情摘要</span>
          </el-form-item>

          <el-form-item label="持仓/自选 P0 高危与证伪">
            <el-switch v-model="barkForm.enableRiskAlert" />
            <span class="switch-desc">黑天鹅高危事件与选股逻辑证伪实时推送（timeSensitive）</span>
          </el-form-item>

          <el-form-item label="平台运维 / 异常委托告警">
            <el-switch v-model="barkForm.enableOpsAlert" />
            <span class="switch-desc">异常委托、风控熔断或关键调度告警实时通知</span>
          </el-form-item>

          <el-form-item label="美股凌晨收盘静默">
            <el-switch v-model="barkForm.quietUsClose" />
            <span class="switch-desc">开启后美股凌晨收盘复盘使用 passive 静默级别，不响铃不亮屏</span>
          </el-form-item>

          <el-form-item label="可选提示音" prop="sound">
            <el-select
              v-model="barkForm.sound"
              filterable
              allow-create
              clearable
              default-first-option
              placeholder="默认（跟随系统提示音）"
              style="width: 260px"
            >
              <el-option v-for="s in BARK_SOUNDS" :key="s.value" :label="s.label" :value="s.value" />
            </el-select>
          </el-form-item>

          <el-form-item>
            <el-button
              type="primary"
              :loading="barkSaving"
              @click="handleBarkSave"
              v-hasPermi="['trade:bark:edit', 'trade:feishu:edit']"
            >保存配置</el-button>
            <el-button
              type="success"
              plain
              :loading="barkTesting"
              @click="handleBarkTest"
              v-hasPermi="['trade:bark:test', 'trade:feishu:test']"
            >测试推送</el-button>
            <el-button @click="loadBark">重置</el-button>
          </el-form-item>
        </el-form>

        <el-card shadow="never" class="logs-card mt16">
          <template #header>
            <div class="logs-header">
              <span>最近推送历史日志</span>
              <el-button size="small" icon="Refresh" :loading="barkLogsLoading" @click="loadBarkLogs">刷新日志</el-button>
            </div>
          </template>
          <el-alert
            v-if="barkLogsError"
            type="warning"
            show-icon
            :closable="false"
            class="mb12"
            :title="`推送日志加载失败：${barkLogsError}`"
          >
            <template #default>
              <el-button link type="primary" size="small" @click="loadBarkLogs">重试</el-button>
            </template>
          </el-alert>
          <el-table v-if="barkLogs.length" :data="barkLogs" size="small" stripe v-loading="barkLogsLoading">
            <el-table-column label="状态" width="96" align="center">
              <template #default="{ row }">
                <el-tooltip v-if="row.errorMsg" :content="row.errorMsg" placement="top">
                  <el-tag size="small" :type="logStatusType(row.status)" effect="plain">{{ logStatusLabel(row.status) }}</el-tag>
                </el-tooltip>
                <el-tag v-else size="small" :type="logStatusType(row.status)" effect="plain">{{ logStatusLabel(row.status) }}</el-tag>
              </template>
            </el-table-column>
            <el-table-column label="级别" width="112" align="center">
              <template #default="{ row }">
                <el-tag size="small" :type="logLevelType(row.level)" effect="light">{{ logLevelLabel(row.level) }}</el-tag>
              </template>
            </el-table-column>
            <el-table-column label="市场 / 场景" width="145">
              <template #default="{ row }">
                <span>{{ marketLabel(row.market) }} · {{ slotLabel(row.slot) }}</span>
              </template>
            </el-table-column>
            <el-table-column label="时间" width="165">
              <template #default="{ row }">{{ formatLogTime(row.createTime) }}</template>
            </el-table-column>
            <el-table-column label="摘要" min-width="260" show-overflow-tooltip>
              <template #default="{ row }">
                <div class="log-title">{{ row.title || '--' }}<span v-if="row.subtitle" class="log-sub"> · {{ row.subtitle }}</span></div>
                <div v-if="row.body" class="log-body">{{ row.body }}</div>
                <div v-if="row.errorMsg" class="log-err">异常：{{ row.errorMsg }}</div>
              </template>
            </el-table-column>
          </el-table>
          <el-empty v-else-if="!barkLogsLoading && !barkLogsError" :image-size="52" description="暂无 Bark 推送记录" />
        </el-card>
      </el-tab-pane>

      <!-- Tab 2: 飞书推送（完整保留既有功能） -->
      <el-tab-pane label="飞书推送" name="feishu">
        <div class="feishu-wrap">
          <el-alert
            title="仅飞书。个人与群分开订阅，两边都开才双发。非交易日、空清单、停牌日默认不推。卡片版式固定并含免责声明。"
            type="info"
            show-icon
            :closable="false"
            class="mb16"
          />
          <el-form :model="form" label-width="140px" v-loading="loading">
            <el-form-item label="个人会话">
              <el-switch v-model="form.personalEnabled" />
            </el-form-item>
            <el-form-item label="个人 Webhook">
              <el-input v-model="form.personalWebhook" placeholder="飞书自定义机器人 Webhook" />
            </el-form-item>
            <el-form-item label="群">
              <el-switch v-model="form.groupEnabled" />
            </el-form-item>
            <el-form-item label="群 Webhook">
              <el-input v-model="form.groupWebhook" placeholder="把机器人拉进群后填写群 Webhook" />
            </el-form-item>
            <el-form-item label="推送时间">
              <el-time-select
                v-model="form.pushTime"
                start="08:00"
                step="00:15"
                end="22:00"
                placeholder="用户本地时间"
              />
            </el-form-item>
            <el-form-item label="时区">
              <el-input v-model="form.timezone" placeholder="Asia/Shanghai" />
            </el-form-item>
            <el-form-item>
              <el-button type="primary" :loading="saving" @click="handleSave" v-hasPermi="['trade:feishu:edit']">保存</el-button>
              <el-button @click="handleTest('personal')" v-hasPermi="['trade:feishu:test']">测试个人</el-button>
              <el-button @click="handleTest('group')" v-hasPermi="['trade:feishu:test']">测试群</el-button>
            </el-form-item>
          </el-form>
          <p class="muted">口径为策略摘要而非荐股。模板不可改版式。</p>
        </div>
      </el-tab-pane>
    </el-tabs>
  </div>
</template>

<script setup name="TradeFeishuPushIndex">
import {
  getFeishuConfig,
  saveFeishuConfig,
  testFeishuPush,
  getBarkConfig,
  saveBarkConfig,
  testBarkPush,
  getBarkLogs
} from '@/api/trade'
import { sanitizeHttpUrl } from '@/utils/validate'
import { formatBeijingTime } from '@/utils/beijingTime'

const { proxy } = getCurrentInstance()
const route = useRoute()

const activeTab = ref(route.query.tab === 'feishu' ? 'feishu' : 'bark')

// ====================== Bark 推送配置 ======================
const BARK_SOUNDS = [
  { label: '默认（系统提示音）', value: '' },
  { label: 'alarm（警报）', value: 'alarm' },
  { label: 'bell（清脆铃声）', value: 'bell' },
  { label: 'calypso（轻快）', value: 'calypso' },
  { label: 'chime（风铃）', value: 'chime' },
  { label: 'glass（玻璃）', value: 'glass' },
  { label: 'gotosleep（柔和）', value: 'gotosleep' },
  { label: 'minuet（小步舞曲）', value: 'minuet' },
  { label: 'newmail（新消息）', value: 'newmail' },
  { label: 'noir（低沉）', value: 'noir' },
  { label: 'shake（震动感）', value: 'shake' },
  { label: 'telegraph（电报）', value: 'telegraph' },
  { label: 'tiptoes（轻点）', value: 'tiptoes' },
  { label: 'update（更新提示）', value: 'update' }
]

const barkFormRef = ref(null)
const barkLoading = ref(false)
const barkSaving = ref(false)
const barkTesting = ref(false)
const barkError = ref('')
const barkLastError = ref('')
const barkDeviceKeyConfigured = ref(false)
const barkLogsLoading = ref(false)
const barkLogsError = ref('')
const barkLogs = ref([])

const barkForm = ref({
  enabled: false,
  serverUrl: 'https://api.day.app',
  deviceKey: '',
  markets: ['CN', 'HK', 'US'],
  enablePremarket: true,
  enableCloseReview: true,
  enableRiskAlert: true,
  enableOpsAlert: false,
  quietUsClose: true,
  sound: ''
})

const barkRules = {
  serverUrl: [
    {
      validator: (_rule, value, callback) => {
        const raw = String(value || '').trim()
        if (!raw) return callback(new Error('请填写 Bark 服务地址'))
        const safe = sanitizeHttpUrl(raw)
        if (!safe || !safe.startsWith('https://')) {
          return callback(new Error('Bark 服务地址仅支持 https:// 协议'))
        }
        return callback()
      },
      trigger: 'blur'
    }
  ],
  sound: [
    {
      validator: (_rule, value, callback) => {
        const raw = String(value || '').trim()
        if (raw && !/^[A-Za-z0-9._-]{1,64}$/.test(raw)) {
          return callback(new Error('提示音名称仅支持字母、数字、点、下划线和短横线（最长 64 字符）'))
        }
        return callback()
      },
      trigger: 'change'
    }
  ],
  markets: [
    {
      validator: (_rule, value, callback) => {
        if (!Array.isArray(value) || value.length === 0) {
          return callback(new Error('请至少选择一个订阅市场'))
        }
        return callback()
      },
      trigger: 'change'
    }
  ]
}

function asBool(val, fallback = false) {
  if (val === undefined || val === null || val === '') return fallback
  if (typeof val === 'boolean') return val
  if (val === 1 || val === '1' || val === 'true') return true
  if (val === 0 || val === '0' || val === 'false') return false
  return Boolean(val)
}

function parseMarkets(raw) {
  const valid = new Set(['CN', 'HK', 'US'])
  const list = Array.isArray(raw)
    ? raw
    : typeof raw === 'string'
      ? raw.split(',')
      : ['CN', 'HK', 'US']
  const out = list
    .map((m) => String(m || '').trim().toUpperCase())
    .filter((m) => valid.has(m))
  return out.length ? [...new Set(out)] : ['CN', 'HK', 'US']
}

function applyBarkData(d = {}) {
  const maskedKey = d.deviceKey ?? d.device_key ?? ''
  barkForm.value = {
    enabled: asBool(d.enabled, false),
    serverUrl: String(d.serverUrl ?? d.server_url ?? '').trim() || 'https://api.day.app',
    deviceKey: maskedKey,
    markets: parseMarkets(d.markets),
    enablePremarket: asBool(d.enablePremarket ?? d.enable_premarket, true),
    enableCloseReview: asBool(d.enableCloseReview ?? d.enable_close_review, true),
    enableRiskAlert: asBool(d.enableRiskAlert ?? d.enable_risk_alert, true),
    enableOpsAlert: asBool(d.enableOpsAlert ?? d.enable_ops_alert, false),
    quietUsClose: asBool(d.quietUsClose ?? d.quiet_us_close, true),
    sound: String(d.sound ?? '')
  }
  barkDeviceKeyConfigured.value = Boolean(
    d.deviceKeyConfigured ?? d.hasDeviceKey ?? d.device_key_configured ?? maskedKey
  )
  barkLastError.value = String(d.lastError ?? d.last_error ?? '')
}

function normalizeLogRow(row = {}) {
  return {
    id: row.id,
    market: row.market || '',
    slot: row.slot || '',
    tradeDate: row.tradeDate ?? row.trade_date ?? '',
    title: row.title || '',
    subtitle: row.subtitle || '',
    body: row.body || '',
    level: row.level || 'active',
    status: row.status || 'sent',
    errorMsg: row.errorMsg ?? row.error_msg ?? '',
    createTime: row.createTime ?? row.create_time ?? ''
  }
}

async function loadBark() {
  barkLoading.value = true
  barkError.value = ''
  try {
    const res = await getBarkConfig()
    applyBarkData(res?.data || {})
  } catch (e) {
    barkError.value = e?.message || '获取 Bark 配置失败'
  } finally {
    barkLoading.value = false
  }
}

async function loadBarkLogs() {
  barkLogsLoading.value = true
  barkLogsError.value = ''
  try {
    const res = await getBarkLogs({ limit: 30 })
    const d = res?.data
    const list = Array.isArray(d) ? d : (d?.items || d?.rows || res?.rows || [])
    barkLogs.value = Array.isArray(list) ? list.map(normalizeLogRow) : []
  } catch (e) {
    barkLogsError.value = e?.message || '获取推送日志失败'
  } finally {
    barkLogsLoading.value = false
  }
}

function buildBarkPayload() {
  const rawKey = String(barkForm.value.deviceKey || '').trim()
  return {
    enabled: Boolean(barkForm.value.enabled),
    serverUrl: String(barkForm.value.serverUrl || 'https://api.day.app').trim().replace(/\/+$/, ''),
    deviceKey: rawKey,
    markets: barkForm.value.markets.slice(),
    enablePremarket: Boolean(barkForm.value.enablePremarket),
    enableCloseReview: Boolean(barkForm.value.enableCloseReview),
    enableRiskAlert: Boolean(barkForm.value.enableRiskAlert),
    enableOpsAlert: Boolean(barkForm.value.enableOpsAlert),
    quietUsClose: Boolean(barkForm.value.quietUsClose),
    sound: String(barkForm.value.sound || '').trim()
  }
}

async function handleBarkSave() {
  if (barkFormRef.value) {
    try {
      await barkFormRef.value.validate()
    } catch {
      return
    }
  }
  barkSaving.value = true
  try {
    const res = await saveBarkConfig(buildBarkPayload())
    if (res?.data && typeof res.data === 'object') {
      applyBarkData(res.data)
    }
    proxy.$modal.msgSuccess(res?.msg || 'Bark 推送配置已保存')
  } catch {
    /* 错误提示已由请求拦截器弹出 */
  } finally {
    barkSaving.value = false
  }
}

async function handleBarkTest() {
  barkTesting.value = true
  try {
    const res = await testBarkPush({})
    proxy.$modal.msgSuccess(res?.msg || res?.data?.message || '已发送 Bark 测试推送')
    loadBarkLogs()
  } catch {
    /* 错误提示已由请求拦截器弹出 */
    loadBarkLogs()
  } finally {
    barkTesting.value = false
  }
}

function logStatusType(st) {
  const s = String(st || '').toLowerCase()
  if (s === 'sent' || s === 'ok' || s === 'success') return 'success'
  if (s === 'failed' || s === 'error') return 'danger'
  return 'info'
}
function logStatusLabel(st) {
  const s = String(st || '').toLowerCase()
  return { sent: '已发送', ok: '已发送', success: '已发送', failed: '失败', error: '失败', skipped: '已跳过' }[s] || st || '--'
}
function logLevelType(lv) {
  const s = String(lv || '')
  if (s === 'timeSensitive' || s === 'critical') return 'danger'
  if (s === 'passive') return 'info'
  return 'primary'
}
function logLevelLabel(lv) {
  const s = String(lv || '')
  return { passive: '静默 passive', active: '常规 active', timeSensitive: '紧急 timeSensitive', critical: '危急 critical' }[s] || s || '--'
}
function marketLabel(m) {
  return { CN: 'A股', HK: '港股', US: '美股', OPS: '运维', TEST: '测试' }[String(m || '').toUpperCase()] || m || '--'
}
function slotLabel(slot) {
  return {
    premarket: '盘前战报',
    close_review: '收盘复盘',
    risk_alert: 'P0高危/证伪',
    ops_alert: '运维告警',
    test: '连通测试'
  }[String(slot || '')] || slot || '--'
}
function formatLogTime(raw) {
  if (!raw) return '--'
  return formatBeijingTime(raw) || String(raw)
}

// ====================== 飞书推送配置（保留原有完整功能） ======================
const loading = ref(false)
const saving = ref(false)
const feishuLoaded = ref(false)
const form = ref({
  personalEnabled: false,
  groupEnabled: false,
  personalWebhook: '',
  groupWebhook: '',
  pushTime: '18:30',
  timezone: 'Asia/Shanghai'
})

async function loadFeishu() {
  loading.value = true
  try {
    const res = await getFeishuConfig()
    form.value = Object.assign(form.value, res.data || {})
    feishuLoaded.value = true
  } finally {
    loading.value = false
  }
}

function handleSave() {
  saving.value = true
  saveFeishuConfig(form.value)
    .then(() => proxy.$modal.msgSuccess('已保存'))
    .catch(() => { /* 错误提示已由请求拦截器弹出 */ })
    .finally(() => { saving.value = false })
}

function handleTest(channel) {
  testFeishuPush({ channel }).then(res => {
    proxy.$modal.msgSuccess(res.msg || '已发送测试卡片')
  }).catch(() => { /* 错误提示已由请求拦截器弹出 */ })
}

function onTabChange(tabName) {
  if (tabName === 'feishu' && !feishuLoaded.value) {
    loadFeishu()
  } else if (tabName === 'bark') {
    loadBark()
    loadBarkLogs()
  }
}

onMounted(() => {
  if (activeTab.value === 'feishu') {
    loadFeishu()
  } else {
    loadBark()
    loadBarkLogs()
  }
})
</script>

<style scoped>
.push-config-page { max-width: 980px; }
.push-form { max-width: 720px; }
.feishu-wrap { max-width: 720px; }
.mb16 { margin-bottom: 16px; }
.mb12 { margin-bottom: 12px; }
.mt16 { margin-top: 16px; }
.mr6 { margin-right: 6px; }
.muted { color: #909399; font-size: 13px; }
.field-hint { margin-top: 4px; font-size: 12px; color: #909399; line-height: 1.5; }
.switch-desc { margin-left: 10px; font-size: 12px; color: #909399; }
.logs-card { border-radius: 8px; }
.logs-header { display: flex; justify-content: space-between; align-items: center; font-weight: 600; }
.log-title { font-weight: 600; font-size: 13px; color: var(--el-text-color-primary); }
.log-sub { font-weight: 400; color: #909399; }
.log-body { font-size: 12px; color: var(--el-text-color-regular); margin-top: 2px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.log-err { font-size: 12px; color: var(--el-color-danger); margin-top: 2px; }
</style>
