package opensync

// Cursor serialization, query parameter normalization, sanitization, and error types.

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
)

func normalizeDatasets(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, errService("datasets 不能为空")
	}
	out := []string{}
	seen := map[string]bool{}
	for _, item := range raw {
		key := strings.TrimSpace(strings.ToLower(item))
		ds := datasetAliases[key]
		if ds == "" {
			ds = datasetAliases[strings.TrimSpace(item)]
		}
		if ds == "" {
			return nil, errService(fmt.Sprintf("不支持的数据集: %s", item))
		}
		if !seen[ds] {
			seen[ds] = true
			out = append(out, ds)
		}
	}
	if len(out) == 0 {
		return nil, errService("datasets 不能为空")
	}
	return out, nil
}

func normalizeMarkets(raw []string) []string {
	if len(raw) == 0 {
		return []string{"US", "CN", "HK"}
	}
	out := []string{}
	for _, item := range raw {
		m := strings.ToUpper(strings.TrimSpace(item))
		if !allowedMarkets[m] {
			continue
		}
		if !contains(out, m) {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return []string{"US", "CN", "HK"}
	}
	return out
}

func normalizeSince(raw string) (string, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", nil
	}
	if !dateRE.MatchString(text) {
		return "", errService("since 必须为 YYYY-MM-DD")
	}
	return text, nil
}

func clampPageSize(limit *int) int {
	if limit == nil {
		return syncPageDefault
	}
	if *limit < 1 {
		return syncPageDefault
	}
	if *limit > syncPageMax {
		return syncPageMax
	}
	return *limit
}

func parseCursor(cursor interface{}) (map[string]interface{}, error) {
	if cursor == nil {
		return nil, nil
	}
	switch v := cursor.(type) {
	case map[string]interface{}:
		return v, nil
	case string:
		text := strings.TrimSpace(v)
		if text == "" {
			return nil, nil
		}
		if strings.Contains(text, "|") {
			parts := strings.Split(text, "|")
			if len(parts) >= 3 {
				return map[string]interface{}{"dataset": parts[0], "table": parts[1], "pk": parts[2]}, nil
			}
		}
		if strings.Contains(text, ":") {
			parts := strings.SplitN(text, ":", 2)
			return map[string]interface{}{"table": parts[0], "pk": parts[1]}, nil
		}
		return nil, errService("cursor 格式不合法")
	default:
		return nil, errService("cursor 格式不合法")
	}
}

func initialCursor(datasets, markets []string) map[string]interface{} {
	ds := datasets[0]
	if ds == influxDataset {
		return map[string]interface{}{"dataset": ds, "market": markets[0], "offset": 0}
	}
	return map[string]interface{}{"dataset": ds, "table": datasetTables[ds][0].Name, "pk": 0}
}

func advanceMySQLCursor(datasets []string, cursor map[string]interface{}, lastPK, rowCount, pageSize int, markets []string) map[string]interface{} {
	dataset := fmt.Sprint(cursor["dataset"])
	table := fmt.Sprint(cursor["table"])
	if rowCount >= pageSize {
		return map[string]interface{}{"dataset": dataset, "table": table, "pk": lastPK}
	}
	specs := datasetTables[dataset]
	names := make([]string, len(specs))
	for i, s := range specs {
		names[i] = s.Name
	}
	index := indexOf(names, table)
	if index >= 0 && index+1 < len(names) {
		return map[string]interface{}{"dataset": dataset, "table": names[index+1], "pk": 0}
	}
	nxt := nextDataset(datasets, dataset)
	if nxt == "" {
		return nil
	}
	if nxt == influxDataset {
		return map[string]interface{}{"dataset": nxt, "market": markets[0], "offset": 0}
	}
	return map[string]interface{}{"dataset": nxt, "table": datasetTables[nxt][0].Name, "pk": 0}
}

func advanceDailyCursor(datasets, markets []string, cursor map[string]interface{}, rows []klineread.DailyPageRow, pageSize int) map[string]interface{} {
	market := strings.ToUpper(strFrom(cursor["market"]))
	offset := intFrom(cursor["offset"]) + len(rows)
	if len(rows) >= pageSize {
		last := rows[len(rows)-1]
		return map[string]interface{}{
			"dataset":     influxDataset,
			"market":      market,
			"offset":      offset,
			"afterDate":   last.Date,
			"afterSymbol": last.Symbol,
		}
	}
	index := indexOf(markets, market)
	if index >= 0 && index+1 < len(markets) {
		return map[string]interface{}{"dataset": influxDataset, "market": markets[index+1], "offset": 0}
	}
	nxt := nextDataset(datasets, influxDataset)
	if nxt == "" || nxt == influxDataset {
		return nil
	}
	return map[string]interface{}{"dataset": nxt, "table": datasetTables[nxt][0].Name, "pk": 0}
}

func cursorValue(m map[string]interface{}) interface{} {
	if m == nil {
		return nil
	}
	return m
}

func nextDataset(datasets []string, current string) string {
	for i, ds := range datasets {
		if ds == current && i+1 < len(datasets) {
			return datasets[i+1]
		}
	}
	return ""
}

func quoteIdent(name string) string {
	if !identRE.MatchString(name) {
		panic(errService("非法数据表或字段名"))
	}
	return "`" + name + "`"
}

func sanitizeValue(column string, raw interface{}, trimCols map[string]bool) interface{} {
	lower := strings.ToLower(column)
	if sensitiveColumns[lower] {
		return nil
	}
	switch v := raw.(type) {
	case nil:
		return nil
	case []byte:
		s := string(v)
		if trimCols[lower] || len(s) > syncTextTrim {
			return trimText(s)
		}
		return s
	case time.Time:
		return v.Format("2006-01-02 15:04:05")
	case sql.NullString:
		if !v.Valid {
			return nil
		}
		if trimCols[lower] || len(v.String) > syncTextTrim {
			return trimText(v.String)
		}
		return v.String
	case sql.NullInt64:
		if !v.Valid {
			return nil
		}
		return v.Int64
	case sql.NullFloat64:
		if !v.Valid {
			return nil
		}
		return v.Float64
	case sql.NullTime:
		if !v.Valid {
			return nil
		}
		return v.Time.Format("2006-01-02 15:04:05")
	default:
		s := fmt.Sprint(v)
		if trimCols[lower] || len(s) > syncTextTrim {
			return trimText(s)
		}
		return v
	}
}

func trimText(s string) string {
	if len(s) <= syncTextTrim {
		return s
	}
	return s[:syncTextTrim] + "…"
}

func extractBearer(authorization string) (string, error) {
	raw := strings.TrimSpace(authorization)
	if raw == "" {
		return "", errAuth("同步令牌不合法")
	}
	if strings.HasPrefix(strings.ToLower(raw), "bearer") {
		parts := strings.SplitN(raw, " ", 2)
		if len(parts) != 2 || strings.TrimSpace(parts[1]) == "" {
			return "", errAuth("同步令牌不合法")
		}
		return strings.TrimSpace(parts[1]), nil
	}
	return raw, nil
}

func strFrom(v interface{}) string {
	if v == nil {
		return ""
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "<nil>" {
		return ""
	}
	return s
}

func contains(list []string, item string) bool {
	for _, v := range list {
		if v == item {
			return true
		}
	}
	return false
}

func indexOf(list []string, item string) int {
	for i, v := range list {
		if v == item {
			return i
		}
	}
	return -1
}

func intFrom(v interface{}) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	case string:
		var n int
		fmt.Sscanf(x, "%d", &n)
		return n
	default:
		return 0
	}
}

type serviceError struct{ msg string }

func errService(msg string) error     { return &serviceError{msg: msg} }
func (e *serviceError) Error() string { return e.msg }

type authError struct{ msg string }

func errAuth(msg string) error     { return &authError{msg: msg} }
func (e *authError) Error() string { return e.msg }

type forbiddenError struct{ msg string }

func errForbidden(msg string) error     { return &forbiddenError{msg: msg} }
func (e *forbiddenError) Error() string { return e.msg }

func IsAuthError(err error) bool {
	var e *authError
	return errors.As(err, &e)
}

func IsForbiddenError(err error) bool {
	var e *forbiddenError
	return errors.As(err, &e)
}

func IsServiceError(err error) bool {
	var e *serviceError
	return errors.As(err, &e)
}
