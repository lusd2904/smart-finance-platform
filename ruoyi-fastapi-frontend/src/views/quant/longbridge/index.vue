<template>
  <div class="app-container quant-longbridge">
    <el-card shadow="never" class="config-card" v-loading="loading">
      <template #header>
        <div class="card-header">
          <span class="card-title">长桥 Longbridge 接入配置</span>
          <div class="header-tags">
            <el-tag v-if="paperMode !== null" :type="paperMode ? 'primary' : 'danger'" effect="plain">
              {{ paperMode ? '模拟账户 (Paper)' : '实盘账户 (Live)' }}
            </el-tag>
            <el-tag
              v-if="statusChecked"
              :type="connected === true ? 'success' : connected === false ? 'danger' : configured ? 'warning' : 'info'"
              effect="dark"
            >
              {{ connected === true ? '已连通' : connected === false ? '连通失败' : configured ? '已配置（待测试）' : '未配置' }}
            </el-tag>
          </div>
        </div>
      </template>

      <el-alert
        v-if="tokenExpiryAlert"
        :title="tokenExpiryAlert.title"
        :type="tokenExpiryAlert.type"
        :closable="false"
        show-icon
        class="mb16"
      />

      <el-alert
        title="填写当前登录账号的长桥开放平台凭据以启用实时行情与交易能力。凭据按账号加密保存，互不可见。"
        type="info"
        :closable="false"
        show-icon
        class="mb16"
      />

      <el-form ref="cfgRef" :model="form" :rules="rules" label-width="130px" style="max-width: 640px">
        <el-form-item label="App Key" prop="appKey">
          <el-input v-model="form.appKey" placeholder="请输入 App Key" autocomplete="off" />
        </el-form-item>
        <el-form-item label="App Secret" prop="appSecret">
          <el-input
            v-model="form.appSecret"
            :type="showSecret ? 'text' : 'password'"
            placeholder="请输入 App Secret"
            autocomplete="new-password"
          >
            <template #suffix>
              <el-icon class="eye-toggle" @click="showSecret = !showSecret">
                <View v-if="showSecret" /><Hide v-else />
              </el-icon>
            </template>
          </el-input>
        </el-form-item>
        <el-form-item label="Access Token" prop="accessToken">
          <el-input
            v-model="form.accessToken"
            :type="showToken ? 'text' : 'password'"
            placeholder="请输入 Access Token"
            autocomplete="new-password"
          >
            <template #suffix>
              <el-icon class="eye-toggle" @click="showToken = !showToken">
                <View v-if="showToken" /><Hide v-else />
              </el-icon>
            </template>
          </el-input>
        </el-form-item>
        <el-form-item label="地区" prop="region">
          <el-select v-model="form.region" placeholder="选择地区" style="width: 220px">
            <el-option label="中国大陆 (cn)" value="cn" />
            <el-option label="香港 (hk)" value="hk" />
            <el-option label="海外 (overseas)" value="overseas" />
          </el-select>
        </el-form-item>
        <el-form-item v-if="tokenExpiresAtText" label="Token 有效期">
          <div class="token-expiry-text" :class="{ expired: tokenExpired }">
            {{ tokenExpiresAtText }}
            <el-tag v-if="tokenExpired" size="small" type="danger" effect="plain" class="ml8">已过期</el-tag>
          </div>
        </el-form-item>
        <el-form-item label="自动交易">
          <div class="switch-hint">本账户自动交易开关在「交易 / 策略执行 / 策略配置」。未配置 Key 时默认关闭。</div>
        </el-form-item>
        <el-form-item>
          <el-button type="primary" :loading="saveLoading" @click="submitForm" v-hasPermi="['quant:longbridge:config']">保 存</el-button>
          <el-button type="success" plain :loading="testLoading" @click="handleTest" v-hasPermi="['quant:longbridge:test']">测试连接</el-button>
          <el-button @click="getConfigData">重 置</el-button>
        </el-form-item>
      </el-form>

      <div class="test-result" v-if="testResult">
        <div class="result-title">
          <el-icon :color="Boolean(testResult.connected) ? '#67c23a' : '#f56c6c'">
            <CircleCheck v-if="Boolean(testResult.connected)" /><CircleClose v-else />
          </el-icon>
          <span>{{ Boolean(testResult.connected) ? '连接成功' : '连接失败' }}</span>
        </div>
        <div class="result-msg">{{ testResult.message || '--' }}</div>
      </div>
    </el-card>
  </div>
</template>

<script setup name="QuantLongbridge">
import { getLongbridgeConfig, updateLongbridgeConfig, testLongbridge } from '@/api/quant';
import { formatBeijingTime } from '@/utils/beijingTime';

const { proxy } = getCurrentInstance();

const loading = ref(false);
const saveLoading = ref(false);
const testLoading = ref(false);
const showSecret = ref(false);
const showToken = ref(false);
const testResult = ref(null);
const statusChecked = ref(false);
const configured = ref(false);
const connected = ref(null);
const paperMode = ref(null);
const tokenExpiresAt = ref('');
const tokenExpiredFlag = ref(null);

const form = ref({
  appKey: '',
  appSecret: '',
  accessToken: '',
  region: 'cn'
});

const rules = {
  appKey: [{ required: true, message: 'App Key 不能为空', trigger: 'blur' }],
  appSecret: [{ required: true, message: 'App Secret 不能为空', trigger: 'blur' }],
  accessToken: [{ required: true, message: 'Access Token 不能为空', trigger: 'blur' }]
};

const tokenExpiresAtMs = computed(() => {
  const raw = tokenExpiresAt.value;
  if (!raw) return null;
  const ms = typeof raw === 'number'
    ? (String(raw).length === 10 ? raw * 1000 : raw)
    : Date.parse(String(raw));
  return Number.isFinite(ms) ? ms : null;
});

const tokenExpired = computed(() => {
  if (tokenExpiredFlag.value === true) return true;
  if (tokenExpiresAtMs.value != null) return tokenExpiresAtMs.value <= Date.now();
  return false;
});

const tokenExpiresAtText = computed(() => {
  if (!tokenExpiresAt.value) return '';
  return formatBeijingTime(tokenExpiresAt.value) || String(tokenExpiresAt.value);
});

const tokenExpiryAlert = computed(() => {
  if (!configured.value) return null;
  if (tokenExpired.value) {
    const at = tokenExpiresAtText.value ? `于 ${tokenExpiresAtText.value} ` : '';
    return {
      type: 'error',
      title: `长桥 Access Token 已${at}过期，行情与交易接口将返回 401003；请前往长桥开放平台重新生成 Token 并在此保存更新。`
    };
  }
  if (tokenExpiresAtMs.value != null) {
    const remainDays = (tokenExpiresAtMs.value - Date.now()) / (24 * 3600 * 1000);
    if (remainDays > 0 && remainDays <= 7) {
      return {
        type: 'warning',
        title: `长桥 Access Token 将于 ${tokenExpiresAtText.value}（约 ${Math.ceil(remainDays)} 天后）过期，请提前更新凭据。`
      };
    }
  }
  return null;
});

function parsePaperFlag(data) {
  if (typeof data?.paper === 'boolean') return data.paper;
  if (typeof data?.isPaper === 'boolean') return data.isPaper;
  const mode = String(data?.accountMode ?? data?.env ?? '').trim().toLowerCase();
  if (mode === 'paper' || mode === 'sim' || mode === 'simulation') return true;
  if (mode === 'live' || mode === 'real' || mode === 'prod') return false;
  return null;
}

/** 查询配置 */
function getConfigData() {
  loading.value = true;
  getLongbridgeConfig().then(response => {
    const data = response.data || {};
    form.value = {
      appKey: data.appKey || '',
      appSecret: data.appSecret || '',
      accessToken: data.accessToken || '',
      region: data.region || 'cn'
    };
    configured.value = !!(data.appKey && data.accessToken);
    connected.value = typeof data.connected === 'boolean' ? data.connected : null;
    paperMode.value = parsePaperFlag(data);
    tokenExpiresAt.value = data.tokenExpiresAt || data.token_expires_at || data.expiresAt || '';
    tokenExpiredFlag.value = typeof data.tokenExpired === 'boolean' ? data.tokenExpired : null;
    statusChecked.value = true;
    loading.value = false;
  }).catch(() => {
    loading.value = false;
  });
}

/** 保存配置 */
function submitForm() {
  proxy.$refs['cfgRef'].validate(valid => {
    if (valid) {
      saveLoading.value = true;
      updateLongbridgeConfig(form.value).then(() => {
        proxy.$modal.msgSuccess('保存成功');
        getConfigData();
      }).catch(() => {
        /* 错误提示已由请求拦截器处理 */
      }).finally(() => {
        saveLoading.value = false;
      });
    }
  });
}

/** 测试连接 */
function handleTest() {
  testLoading.value = true;
  testResult.value = null;
  testLongbridge().then(response => {
    const d = response.data || {};
    const ok = Boolean(d.connected);
    testResult.value = { ...d, connected: ok };
    configured.value = d.configured != null ? Boolean(d.configured) : configured.value;
    connected.value = ok;
    const pFlag = parsePaperFlag(d);
    if (pFlag !== null) paperMode.value = pFlag;
    if (d.tokenExpiresAt || d.token_expires_at) tokenExpiresAt.value = d.tokenExpiresAt || d.token_expires_at;
    if (typeof d.tokenExpired === 'boolean') tokenExpiredFlag.value = d.tokenExpired;
    statusChecked.value = true;
    if (ok) {
      proxy.$modal.msgSuccess(d.message || '连接成功');
    } else {
      proxy.$modal.msgWarning(d.message || '连接失败');
    }
  }).catch(err => {
    const errMsg = err?.message || (typeof err === 'string' ? err : '连接测试失败，请检查长桥凭据与网络');
    connected.value = false;
    statusChecked.value = true;
    testResult.value = { connected: false, message: errMsg };
  }).finally(() => {
    testLoading.value = false;
  });
}

getConfigData();
</script>

<style lang="scss" scoped>
.quant-longbridge {
  .mb16 { margin-bottom: 16px; }
  .config-card {
    border-radius: 14px;
    max-width: 900px;
    .card-header {
      display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px;
      .card-title { font-size: 15px; font-weight: 600; color: var(--text-emphasis, #303133); }
      .header-tags { display: inline-flex; align-items: center; gap: 8px; }
    }
  }
  .ml8 { margin-left: 8px; }
  .token-expiry-text {
    font-size: 13px;
    color: var(--text-emphasis, #303133);
    &.expired { color: var(--el-color-danger); font-weight: 600; }
  }
  .eye-toggle {
    cursor: pointer;
    color: #909399;
    &:hover { color: #409eff; }
  }
  .switch-hint {
    margin-top: 6px;
    font-size: 12px;
    color: var(--el-text-color-secondary);
  }
  .test-result {
    margin-top: 16px;
    padding: 14px 18px;
    border-radius: 10px;
    background: var(--surface-muted, #f5f7fa);
    max-width: 640px;
    .result-title {
      display: flex; align-items: center; gap: 8px;
      font-size: 14px; font-weight: 600; color: var(--text-emphasis, #303133);
    }
    .result-msg {
      margin-top: 6px; font-size: 13px; color: #606266; line-height: 1.6;
    }
  }
}
</style>
