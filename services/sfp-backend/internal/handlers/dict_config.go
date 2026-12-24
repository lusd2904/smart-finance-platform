package handlers

import (
	"net/http"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/response"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

func (s *Server) DictDataByType(w http.ResponseWriter, r *http.Request) {
	dictType := strings.TrimPrefix(r.URL.Path, "/system/dict/data/type/")
	dictType = strings.Trim(dictType, "/")
	if dictType == "" {
		response.Error(w, "字典类型不能为空")
		return
	}
	rows, err := s.DB.ListDictDataByType(r.Context(), dictType)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	response.Success(w, rows)
}

func isSensitiveConfigKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	for _, needle := range []string{"password", "passwd", "secret", "token", "private_key", "privatekey", "apikey", "api_key"} {
		if strings.Contains(k, needle) {
			return true
		}
	}
	return false
}

func (s *Server) ConfigByKey(w http.ResponseWriter, r *http.Request) {
	configKey := strings.TrimPrefix(r.URL.Path, "/system/config/configKey/")
	configKey = strings.Trim(configKey, "/")
	if configKey == "" {
		response.Error(w, "参数键不能为空")
		return
	}
	if isSensitiveConfigKey(configKey) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":403,"msg":"敏感配置项禁止直接读取","success":false}`))
		return
	}
	value, err := s.DB.GetConfigValue(r.Context(), configKey)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	if value == "" {
		if cached, err := s.Redis.Get(r.Context(), "sys_config:"+configKey).Result(); err == nil {
			value = cached
		}
	}
	response.SuccessMsg(w, value)
}
