package aliyun

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/alibabacloud-go/tea/dara"
	"github.com/alibabacloud-go/tea/tea"
)

type responseError struct {
	dara.ResponseError
}

func (responseError) Error() string       { return "test-private-message" }
func (responseError) GetCode() *string    { return tea.String("Conflict") }
func (responseError) GetStatusCode() *int { return tea.Int(409) }
func (responseError) GetData() map[string]interface{} {
	return map[string]interface{}{"requestId": "req", "Detail": "test-private-message"}
}

func TestErrorHandling(t *testing.T) {
	for _, tt := range []struct {
		name, code         string
		err                error
		notFound, conflict bool
	}{
		{"tea", "FunctionNotFound", sdkError(404, "FunctionNotFound"), true, false},
		{"不同状态码", "FunctionNotFound", sdkError(403, "FunctionNotFound"), false, false},
		{"不同错误码", "Denied", sdkError(404, "Denied"), false, false},
		{"冲突后缀", "TriggerAlreadyExists", sdkError(400, "TriggerAlreadyExists"), false, true},
		{"结构化错误", "Conflict", responseError{}, false, true},
		{"dara", "TriggerNotFound", &dara.SDKError{
			Code: tea.String("TriggerNotFound"), StatusCode: tea.Int(404),
			Data: tea.String(`{"requestId":"req","Secret":"test-private-message"}`),
		}, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := fmt.Errorf("调用失败: %w", tt.err)
			if isNotFound(err) != tt.notFound || isConflict(err) != tt.conflict {
				t.Fatal("错误分类不匹配")
			}
			if got, want := sanitize(err).Error(), "阿里云 API 错误 "+tt.code+" (RequestId: req)"; got != want {
				t.Fatalf("脱敏错误=%q，预期=%q", got, want)
			}
		})
	}
	err := fmt.Errorf("调用失败: %w", context.Canceled)
	if sanitize(err) != err || sanitize(nil) != nil {
		t.Fatal("应保留非 SDK 错误链")
	}
}

func sdkError(status int, code string) *tea.SDKError {
	return &tea.SDKError{Code: tea.String(code), StatusCode: tea.Int(status), Message: tea.String("test-private-message"),
		Data: tea.String(`{"RequestId":"req","Secret":"test-private-message"}`)}
}

func TestSDKFactoryRequiresCredentials(t *testing.T) {
	t.Setenv("ALIBABA_CLOUD_ACCESS_KEY_ID", "")
	t.Setenv("ALIBABA_CLOUD_ACCESS_KEY_SECRET", "test-private-message")
	t.Setenv("ALIBABA_CLOUD_SECURITY_TOKEN", "")
	if _, err := NewSDKFactoryFromEnv(); err == nil || !strings.Contains(err.Error(), "请设置") || strings.Contains(err.Error(), "test-private-message") {
		t.Fatalf("应安全拒绝缺失凭证: %v", err)
	}
	t.Setenv("ALIBABA_CLOUD_ACCESS_KEY_ID", "test-aliyun-id")
	t.Setenv("ALIBABA_CLOUD_ACCESS_KEY_SECRET", "")
	if _, err := NewSDKFactoryFromEnv(); err == nil {
		t.Fatal("应拒绝缺失密钥")
	}
}

func TestIsNotFound(t *testing.T) {
	for _, tt := range []struct {
		status int
		code   string
		want   bool
	}{
		{404, "FunctionNotFound", true},
		{404, "TriggerNotFound", true},
		{403, "FunctionNotFound", false},
		{409, "TriggerNotFound", false},
		{404, "InvalidAccessKeyId.NotFound", false},
		{404, "OtherNotFound", false},
	} {
		t.Run(fmt.Sprintf("%d/%s", tt.status, tt.code), func(t *testing.T) {
			err := fmt.Errorf("调用失败: %w", sdkError(tt.status, tt.code))
			if got := isNotFound(err); got != tt.want {
				t.Errorf("isNotFound=%v，预期=%v", got, tt.want)
			}
		})
	}
}
