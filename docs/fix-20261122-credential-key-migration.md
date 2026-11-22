# 凭据加密密钥治理与数据迁移方案（S7a / S7b / S7c，2026-11-22）

## 现状
- trade-exec `DecryptCredential`：Fernet(SHA256(CREDENTIAL_ENCRYPTION_KEY))，密文**无版本 / kid**；
  APP_ENV 非生产时曾回退为 SHA256(JWT_SECRET_KEY)。
- sfpshared `EncryptCredentialStrict`（sfp-intel AI 模型 API Key）已写 `v1:` 前缀，但仍无 kid。
- 库中可能存在历史明文凭据（`DecryptOrRaw` 曾静默放行）。

## 本次代码已做
1. S7a：形如 Fernet 密文但解密失败时返回空串并计数告警，不再把密文当明文发给券商；历史明文仍兼容放行但会告警。
2. S7b：trade-exec 仅在 APP_ENV ∈ {dev, development, local, test, ci} 时允许 JWT 派生，其余环境（含 staging / 空值）必须配置 CREDENTIAL_ENCRYPTION_KEY；
   compose 中 sfp-intel 透传 CREDENTIAL_ENCRYPTION_KEY。
3. S7c 密钥环底座已合入代码：`services/sfpshared/crypto/fernet.go` 已提供 `KeyRing`、`ParseKeyRing`、`NewKeyRingFromEnv`（读取 `CREDENTIAL_ENCRYPTION_ACTIVE_KID` 与 `CREDENTIAL_ENCRYPTION_KEYRING`，支持 `v2:<kid>:<fernet-token>`、向下兼容 `v1:` 与无前缀旧密文）；`trade-exec/crypto.go` 的 `looksLikeFernetToken` 与测试已兼容 `v1:` / `v2:` 前缀。

## 后续步骤（需排期，涉及存量数据重加密迁移）
1. **业务入口接入与只读兼容期**：在确认需要启用多密钥轮换的环境配置 `CREDENTIAL_ENCRYPTION_ACTIVE_KID` / `CREDENTIAL_ENCRYPTION_KEYRING`，保持解密兼容顺序：`v2:<kid>` → `v1:` → 无前缀 Fernet（当前密钥）→ 无前缀 Fernet（JWT 派生，仅迁移任务使用）→ 判定为历史明文（ErrLegacyPlaintext）。
3. **一次性迁移任务**（建议做成 market-worker / quant-worker 的一次性 job，或单独 cmd）：
   ```sql
   -- 1) 备份
   CREATE TABLE quant_longbridge_config_bak_20261122 AS SELECT * FROM quant_longbridge_config;
   CREATE TABLE ai_models_bak_20261122 AS SELECT * FROM ai_models;
   ```
   逐行读取 app_secret / access_token / ai_models.api_key → 用上述兼容顺序解密 → 以 Primary kid 重新加密写回 `v2:<kid>:...`；
   统计并输出：成功数、历史明文数、无法解密数（无法解密的需用户重新录入）。
4. **切换**：确认无 v1 / 无前缀数据后，删除 JWT 派生与明文放行分支；`DecryptOrRaw` 改为返回 error。
5. **轮换**：新增 kid 作为 Primary → 后台重加密 → 旧 kid 保留只读 1 个周期后移除。
