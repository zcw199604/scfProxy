package aliyun

import (
	"context"
	"errors"
	"os"

	openapi "github.com/alibabacloud-go/darabonba-openapi/v2/client"
	fc "github.com/alibabacloud-go/fc-20230330/v4/client"
	"github.com/alibabacloud-go/tea/dara"
)

// API 是部署管理需要的 FC 3.0 接口，测试使用本地假实现。
type API interface {
	CreateFunctionWithContext(context.Context, *fc.CreateFunctionRequest, map[string]*string, *dara.RuntimeOptions) (*fc.CreateFunctionResponse, error)
	GetFunctionWithContext(context.Context, *string, *fc.GetFunctionRequest, map[string]*string, *dara.RuntimeOptions) (*fc.GetFunctionResponse, error)
	UpdateFunctionWithContext(context.Context, *string, *fc.UpdateFunctionRequest, map[string]*string, *dara.RuntimeOptions) (*fc.UpdateFunctionResponse, error)
	DeleteFunctionWithContext(context.Context, *string, map[string]*string, *dara.RuntimeOptions) (*fc.DeleteFunctionResponse, error)
	ListFunctionsWithContext(context.Context, *fc.ListFunctionsRequest, map[string]*string, *dara.RuntimeOptions) (*fc.ListFunctionsResponse, error)
	CreateTriggerWithContext(context.Context, *string, *fc.CreateTriggerRequest, map[string]*string, *dara.RuntimeOptions) (*fc.CreateTriggerResponse, error)
	ListTriggersWithContext(context.Context, *string, *fc.ListTriggersRequest, map[string]*string, *dara.RuntimeOptions) (*fc.ListTriggersResponse, error)
	DeleteTriggerWithContext(context.Context, *string, *string, map[string]*string, *dara.RuntimeOptions) (*fc.DeleteTriggerResponse, error)
}

var _ API = (*fc.Client)(nil)

// Factory 为指定地域创建客户端，构造时不请求云 API。
type Factory func(region string) (API, error)

// NewSDKFactoryFromEnv 仅读取显式提供的环境变量凭证。
func NewSDKFactoryFromEnv() (Factory, error) {
	id := os.Getenv("ALIBABA_CLOUD_ACCESS_KEY_ID")
	key := os.Getenv("ALIBABA_CLOUD_ACCESS_KEY_SECRET")
	token := os.Getenv("ALIBABA_CLOUD_SECURITY_TOKEN")
	if id == "" || key == "" {
		return nil, errors.New("请设置 ALIBABA_CLOUD_ACCESS_KEY_ID 和 ALIBABA_CLOUD_ACCESS_KEY_SECRET 环境变量")
	}
	return func(region string) (API, error) {
		client, err := fc.NewClient(&openapi.Config{
			AccessKeyId: ref(id), AccessKeySecret: ref(key), SecurityToken: ref(token),
			RegionId: ref(region), Endpoint: ref("fcv3." + region + ".aliyuncs.com"),
			ConnectTimeout: ref(10000), ReadTimeout: ref(120000),
		})
		if err != nil {
			return nil, sanitize(err)
		}
		return client, nil
	}, nil
}

func ref[T any](v T) *T { return &v }

func value[T any](p *T) (v T) {
	if p != nil {
		return *p
	}
	return v
}
