package aliyun

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/alibabacloud-go/tea/dara"
	"github.com/alibabacloud-go/tea/tea"

	"github.com/zcw199604/scfproxy/internal/deploy"
)

func errorInfo(err error) (code string, status int, requestID string, sdk bool) {
	var teaErr *tea.SDKError
	if errors.As(err, &teaErr) {
		return value(teaErr.Code), value(teaErr.StatusCode), requestIDFromJSON(value(teaErr.Data)), true
	}
	var responseErr dara.ResponseError
	if errors.As(err, &responseErr) {
		return value(responseErr.GetCode()), value(responseErr.GetStatusCode()), requestIDFromData(responseErr.GetData()), true
	}
	var daraErr *dara.SDKError
	if errors.As(err, &daraErr) {
		return value(daraErr.Code), value(daraErr.StatusCode), requestIDFromJSON(value(daraErr.Data)), true
	}
	return "", 0, "", false
}

func requestIDFromJSON(data string) string {
	var fields map[string]interface{}
	if json.Unmarshal([]byte(data), &fields) != nil {
		return ""
	}
	return requestIDFromData(fields)
}

func requestIDFromData(data map[string]interface{}) string {
	for _, key := range []string{"RequestId", "requestId"} {
		if id, ok := data[key].(string); ok && id != "" {
			return id
		}
	}
	return ""
}

func isNotFound(err error) bool {
	code, status, _, _ := errorInfo(err)
	return status == 404 && (code == "FunctionNotFound" || code == "TriggerNotFound")
}

func isConflict(err error) bool {
	code, status, _, _ := errorInfo(err)
	return status == 409 || strings.HasSuffix(code, "AlreadyExists")
}

func sanitize(err error) error {
	code, _, requestID, sdk := errorInfo(err)
	if !sdk {
		return err
	}
	return errors.New(deploy.Redact(fmt.Sprintf("阿里云 API 错误 %s (RequestId: %s)", code, requestID)))
}
