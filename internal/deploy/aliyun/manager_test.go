package aliyun

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	fc "github.com/alibabacloud-go/fc-20230330/v4/client"
	"github.com/alibabacloud-go/tea/dara"

	"github.com/zcw199604/scfproxy/internal/deploy"
)

type fakeAPI struct {
	API
	create         func(*fc.CreateFunctionInput) error
	get            func() (*fc.Function, error)
	update         func(*fc.UpdateFunctionInput) error
	list           func(*fc.ListFunctionsRequest) (*fc.ListFunctionsOutput, error)
	triggers       func(string) (*fc.ListTriggersOutput, error)
	createTrigger  func(*fc.CreateTriggerInput) (*fc.Trigger, error)
	deleteTrigger  func(string) error
	deleteFunction func() error
}

func (a *fakeAPI) CreateFunctionWithContext(_ context.Context, r *fc.CreateFunctionRequest, _ map[string]*string, _ *dara.RuntimeOptions) (*fc.CreateFunctionResponse, error) {
	return nil, a.create(r.Body)
}
func (a *fakeAPI) GetFunctionWithContext(_ context.Context, _ *string, _ *fc.GetFunctionRequest, _ map[string]*string, _ *dara.RuntimeOptions) (*fc.GetFunctionResponse, error) {
	f, err := a.get()
	return &fc.GetFunctionResponse{Body: f}, err
}
func (a *fakeAPI) UpdateFunctionWithContext(_ context.Context, _ *string, r *fc.UpdateFunctionRequest, _ map[string]*string, _ *dara.RuntimeOptions) (*fc.UpdateFunctionResponse, error) {
	return nil, a.update(r.Body)
}
func (a *fakeAPI) ListFunctionsWithContext(_ context.Context, r *fc.ListFunctionsRequest, _ map[string]*string, _ *dara.RuntimeOptions) (*fc.ListFunctionsResponse, error) {
	p, err := a.list(r)
	return &fc.ListFunctionsResponse{Body: p}, err
}
func (a *fakeAPI) ListTriggersWithContext(_ context.Context, _ *string, r *fc.ListTriggersRequest, _ map[string]*string, _ *dara.RuntimeOptions) (*fc.ListTriggersResponse, error) {
	p, err := a.triggers(value(r.NextToken))
	return &fc.ListTriggersResponse{Body: p}, err
}
func (a *fakeAPI) CreateTriggerWithContext(_ context.Context, _ *string, r *fc.CreateTriggerRequest, _ map[string]*string, _ *dara.RuntimeOptions) (*fc.CreateTriggerResponse, error) {
	tr, err := a.createTrigger(r.Body)
	return &fc.CreateTriggerResponse{Body: tr}, err
}
func (a *fakeAPI) DeleteTriggerWithContext(_ context.Context, _ *string, tr *string, _ map[string]*string, _ *dara.RuntimeOptions) (*fc.DeleteTriggerResponse, error) {
	return nil, a.deleteTrigger(value(tr))
}
func (a *fakeAPI) DeleteFunctionWithContext(_ context.Context, _ *string, _ map[string]*string, _ *dara.RuntimeOptions) (*fc.DeleteFunctionResponse, error) {
	return nil, a.deleteFunction()
}

const functionName = "scfproxy-cn-hangzhou-1"
const publicURL = "wss://fc.example.test/a?x=1"

func options() deploy.Options {
	return deploy.Options{Regions: []string{"cn-hangzhou"}, Count: 1, Concurrency: 1, Prefix: "scfproxy",
		Runtime: "custom.debian12", Token: "test-new-token", Package: []byte("zip"), Memory: 128, Timeout: 3600, MaxConcurrency: 10}
}

func managedFunction() *fc.Function {
	return &fc.Function{FunctionName: ref(functionName), Description: ref("scfproxy"), InstanceConcurrency: ref(int32(10))}
}

func trigger(name, qualifier, url string) *fc.Trigger {
	return &fc.Trigger{TriggerName: ref(name), Qualifier: ref(qualifier), TriggerType: ref("http"), HttpTrigger: &fc.HTTPTrigger{UrlInternet: ref(url)}}
}

func fakeManager(a *fakeAPI) *Manager {
	return &Manager{Factory: func(string) (API, error) { return a, nil }, PollInterval: time.Microsecond, WaitTimeout: time.Second}
}

func deployOneForTest(t *testing.T, m *Manager, o deploy.Options) deploy.Result {
	t.Helper()
	rs, err := m.Deploy(context.Background(), o)
	if err != nil || len(rs) != 1 {
		t.Fatalf("部署结果数=%d，错误=%v", len(rs), err)
	}
	return rs[0]
}

func TestDeployCreatesFunctionAndTrigger(t *testing.T) {
	o := options()
	a := &fakeAPI{
		create: func(r *fc.CreateFunctionInput) error {
			c := r.CustomRuntimeConfig
			if value(r.FunctionName) != functionName || value(r.Runtime) != o.Runtime || value(r.Handler) != "index.handler" ||
				c == nil || len(c.Command) != 1 || value(c.Command[0]) != "/code/scf-server" || value(c.Port) != 9000 ||
				value(r.MemorySize) != 128 || value(r.Cpu) != 0.1 || value(r.DiskSize) != 512 ||
				value(r.InstanceConcurrency) != 10 || value(r.Timeout) != 3600 || !value(r.InternetAccess) ||
				value(r.Code.ZipFile) != "emlw" || value(r.Description) != "scfproxy" ||
				len(r.Tags) != 1 || value(r.Tags[0].Key) != "managed-by" || value(r.Tags[0].Value) != "scfproxy" ||
				value(r.EnvironmentVariables["SCFPROXY_TOKEN"]) != o.Token || value(r.EnvironmentVariables["GOMEMLIMIT"]) != "80MiB" {
				t.Error("CreateFunction 参数不匹配")
			}
			return nil
		},
		get:      func() (*fc.Function, error) { return managedFunction(), nil },
		triggers: func(string) (*fc.ListTriggersOutput, error) { return &fc.ListTriggersOutput{}, nil },
		createTrigger: func(r *fc.CreateTriggerInput) (*fc.Trigger, error) {
			var got struct {
				AuthType           string
				Methods            []string
				DisableURLInternet *bool
			}
			err := json.Unmarshal([]byte(value(r.TriggerConfig)), &got)
			if err != nil || got.AuthType != "anonymous" || !reflect.DeepEqual(got.Methods, []string{"GET"}) ||
				got.DisableURLInternet == nil || *got.DisableURLInternet || value(r.TriggerType) != "http" ||
				value(r.Qualifier) != "LATEST" || value(r.TriggerName) != "scfproxy-ws" {
				t.Error("CreateTrigger 参数不匹配")
			}
			return trigger("scfproxy-ws", "LATEST", "https://fc.example.test/a?x=1"), nil
		},
	}
	if r := deployOneForTest(t, fakeManager(a), o); r.Err != nil || r.URL != publicURL || r.Status != "Active" || r.Existed {
		t.Fatalf("结果=%+v", r)
	}
}

func TestDeployExistingAndTriggerConflict(t *testing.T) {
	for _, mode := range []string{"已有触发器", "补建", "触发器冲突", "触发器冲突但查不到", "归属不匹配", "函数冲突但查不到", "触发器分页循环"} {
		t.Run(mode, func(t *testing.T) {
			var created, listed int
			a := &fakeAPI{
				create: func(*fc.CreateFunctionInput) error { return sdkError(409, "ConcurrentWrite") },
				get: func() (*fc.Function, error) {
					f := managedFunction()
					f.LastUpdateStatus = ref("Failed")
					switch mode {
					case "归属不匹配":
						f.Description = ref("other")
					case "函数冲突但查不到":
						return nil, sdkError(404, "FunctionNotFound")
					}
					return f, nil
				},
				triggers: func(page string) (*fc.ListTriggersOutput, error) {
					listed++
					switch {
					case mode == "已有触发器" && page == "":
						return &fc.ListTriggersOutput{NextToken: ref("p2"), Triggers: []*fc.Trigger{trigger("old", "v1", "https://old.example.test")}}, nil
					case mode == "已有触发器" || mode == "触发器冲突" && created == 1:
						return &fc.ListTriggersOutput{Triggers: []*fc.Trigger{trigger("latest", "LATEST", publicURL)}}, nil
					case mode == "触发器分页循环":
						return &fc.ListTriggersOutput{NextToken: ref("same")}, nil
					default:
						return &fc.ListTriggersOutput{}, nil
					}
				},
				createTrigger: func(*fc.CreateTriggerInput) (*fc.Trigger, error) {
					created++
					if strings.HasPrefix(mode, "触发器冲突") {
						return nil, sdkError(409, "TriggerConflict")
					}
					return trigger("latest", "LATEST", publicURL), nil
				},
			}
			r := deployOneForTest(t, fakeManager(a), options())
			switch mode {
			case "归属不匹配", "函数冲突但查不到", "触发器分页循环", "触发器冲突但查不到":
				want := map[string]string{"归属不匹配": "归属", "函数冲突但查不到": "ConcurrentWrite",
					"触发器分页循环": "NextToken", "触发器冲突但查不到": "TriggerConflict"}[mode]
				if r.Err == nil || !strings.Contains(r.Err.Error(), want) {
					t.Errorf("结果=%+v，预期错误含 %q", r, want)
				}
				if mode != "触发器冲突但查不到" && created != 0 {
					t.Error("不应创建触发器")
				}
				if (mode == "归属不匹配" || mode == "函数冲突但查不到") && listed != 0 {
					t.Error("归属复核失败后不应读取触发器")
				}
			default:
				if r.Err != nil || !r.Existed || r.URL != publicURL || (created == 0) != (mode == "已有触发器") {
					t.Fatalf("结果=%+v，创建触发器次数=%d", r, created)
				}
			}
		})
	}
}

func TestDeployUpdatePreservesConfiguration(t *testing.T) {
	for _, mode := range []string{"代码", "代码且无触发器", "配置", "同时更新", "缺少令牌"} {
		t.Run(mode, func(t *testing.T) {
			o := options()
			o.Memory, o.MaxConcurrency = 256, 20
			o.UpdateCode = mode != "配置"
			o.UpdateConfig = mode == "配置" || mode == "同时更新"
			f := managedFunction()
			f.EnvironmentVariables = map[string]*string{"SCFPROXY_TOKEN": ref("test-existing-token"), "OTHER": ref("keep"), "GOMEMLIMIT": ref("80MiB")}
			if mode == "缺少令牌" {
				delete(f.EnvironmentVariables, "SCFPROXY_TOKEN")
			}
			wantLayers := []string{}
			if mode != "配置" {
				wantLayers = []string{"layer:one", "layer:two"}
				for _, arn := range wantLayers {
					f.Layers = append(f.Layers, &fc.FunctionLayer{Arn: ref(arn)})
				}
			}
			gets, updates := 0, 0
			a := &fakeAPI{
				create: func(*fc.CreateFunctionInput) error { return sdkError(409, "FunctionAlreadyExists") },
				get: func() (*fc.Function, error) {
					gets++
					current := *f
					if gets == 2 {
						current.State = ref("Inactive")
						current.LastUpdateStatus = ref("InProgress")
					} else if gets == 3 {
						current.State = ref("Active")
						current.LastUpdateStatus = ref("InProgress")
					} else if gets > 3 {
						current.State = ref("Active")
						current.LastUpdateStatus = ref("Successful")
					}
					return &current, nil
				},
				update: func(r *fc.UpdateFunctionInput) error {
					updates++
					b, err := json.Marshal(r)
					if err != nil {
						t.Error("更新请求序列化失败")
						return err
					}
					var body struct {
						EnvironmentVariables map[string]string
						Layers               []string
					}
					wantMem := "80MiB"
					if o.UpdateConfig {
						wantMem = "160MiB"
					}
					if json.Unmarshal(b, &body) != nil || !reflect.DeepEqual(body.Layers, wantLayers) ||
						!reflect.DeepEqual(body.EnvironmentVariables, map[string]string{"SCFPROXY_TOKEN": "test-existing-token", "OTHER": "keep", "GOMEMLIMIT": wantMem}) {
						t.Error("更新没有完整保留环境变量和层")
					}
					if (r.Code != nil) != o.UpdateCode || r.Code != nil && value(r.Code.ZipFile) != "emlw" ||
						(r.MemorySize != nil) != o.UpdateConfig || (r.Cpu != nil) != o.UpdateConfig || (r.InstanceConcurrency != nil) != o.UpdateConfig ||
						o.UpdateConfig && (value(r.MemorySize) != 256 || value(r.Cpu) != 0.15 || value(r.InstanceConcurrency) != 20) ||
						r.Runtime != nil || r.Timeout != nil {
						t.Error("更新字段超出请求范围或缺失")
					}
					return nil
				},
				triggers: func(string) (*fc.ListTriggersOutput, error) {
					if gets != 4 {
						t.Error("更新就绪前读取了 URL")
					}
					if mode == "代码且无触发器" {
						return &fc.ListTriggersOutput{}, nil
					}
					return &fc.ListTriggersOutput{Triggers: []*fc.Trigger{trigger("latest", "LATEST", publicURL)}}, nil
				},
			}
			r := deployOneForTest(t, fakeManager(a), o)
			switch mode {
			case "缺少令牌":
				if r.Err == nil || !strings.Contains(r.Err.Error(), "SCFPROXY_TOKEN") || updates != 0 {
					t.Fatalf("结果=%+v，更新次数=%d", r, updates)
				}
			case "代码且无触发器":
				if !r.Updated || r.Err == nil || updates != 1 {
					t.Fatalf("结果=%+v，更新次数=%d", r, updates)
				}
			default:
				if r.Err != nil || r.URL != publicURL || updates != 1 || r.Updated != o.UpdateCode || r.ConfigUpdated != o.UpdateConfig ||
					value(f.EnvironmentVariables["GOMEMLIMIT"]) != "80MiB" {
					t.Fatalf("结果=%+v，更新次数=%d", r, updates)
				}
			}
		})
	}
}

func TestDeployStateErrors(t *testing.T) {
	t.Setenv("ALIBABA_CLOUD_ACCESS_KEY_SECRET", "test-private-message")
	for _, tt := range []struct{ state, update, want string }{
		{"Failed", "", "[已隐藏]"},
		{"Active", "Failed", "[已隐藏]"},
		{"Pending", "", "超时"},
		{"Inactive", "", "--update-code"},
	} {
		t.Run(tt.state+"/"+tt.update, func(t *testing.T) {
			o := options()
			o.UpdateCode = tt.update != ""
			gets := 0
			a := &fakeAPI{
				create: func(*fc.CreateFunctionInput) error { return sdkError(409, "FunctionAlreadyExists") },
				update: func(*fc.UpdateFunctionInput) error { return nil },
				get: func() (*fc.Function, error) {
					gets++
					f := managedFunction()
					f.State, f.LastUpdateStatus = ref(tt.state), ref(tt.update)
					f.StateReason, f.LastUpdateStatusReason = ref("test-private-message"), ref("test-private-message")
					if gets == 1 {
						f.EnvironmentVariables = map[string]*string{"SCFPROXY_TOKEN": ref("test-existing-token")}
					}
					f.LastUpdateStatusReason = ref("test-existing-token test-private-message")
					return f, nil
				},
			}
			m := fakeManager(a)
			m.WaitTimeout = 10 * time.Millisecond
			r := deployOneForTest(t, m, o)
			if r.Err == nil || !strings.Contains(r.Err.Error(), tt.want) || strings.Contains(r.Err.Error(), "test-private-message") ||
				strings.Contains(r.Err.Error(), "test-existing-token") {
				t.Fatalf("错误=%v", r.Err)
			}
			if tt.state == "Pending" && !errors.Is(r.Err, context.DeadlineExceeded) {
				t.Fatalf("应保留超时错误链: %v", r.Err)
			}
		})
	}
}

func TestListPaginatesFiltersAndReadsDetails(t *testing.T) {
	a := &fakeAPI{
		list: func(r *fc.ListFunctionsRequest) (*fc.ListFunctionsOutput, error) {
			if value(r.Prefix) != "scfproxy-" || value(r.FcVersion) != "v3" {
				t.Error("ListFunctions 应限定前缀和 FC 版本")
			}
			f := managedFunction()
			f.InstanceConcurrency = nil
			if r.NextToken == nil {
				other := managedFunction()
				other.Description = ref("other")
				return &fc.ListFunctionsOutput{Functions: []*fc.Function{f, other}, NextToken: ref("p2")}, nil
			}
			if value(r.NextToken) != "p2" {
				t.Error("分页标记不匹配")
			}
			other := managedFunction()
			other.FunctionName = ref("other-cn-hangzhou-1")
			f.FunctionName = ref("scfproxy-cn-hangzhou-2")
			return &fc.ListFunctionsOutput{Functions: []*fc.Function{f, other}}, nil
		},
	}
	gets, listTriggers := 0, 0
	a.get = func() (*fc.Function, error) {
		gets++
		if gets == 2 {
			return nil, sdkError(403, "DetailDenied")
		}
		f := managedFunction()
		f.State = ref("Active")
		return f, nil
	}
	a.triggers = func(string) (*fc.ListTriggersOutput, error) {
		listTriggers++
		if listTriggers == 2 {
			return nil, sdkError(403, "TriggerDenied")
		}
		return &fc.ListTriggersOutput{Triggers: []*fc.Trigger{trigger("latest", "LATEST", publicURL)}}, nil
	}
	got, err := fakeManager(a).List(context.Background(), options().Regions, "scfproxy")
	if err != nil || len(got) != 2 {
		t.Fatalf("结果=%+v，错误=%v", got, err)
	}
	if got[0].Status != "Active" || value(got[0].MaxConcurrency) != 10 || got[0].URL != publicURL || got[0].EgressIP != "" {
		t.Errorf("详情=%+v", got[0])
	}
	if got[1].Status != "-" || got[1].URLWarning == nil {
		t.Fatalf("详情失败结果=%+v", got[1])
	}
	warning := got[1].URLWarning.Error()
	if !strings.Contains(warning, "DetailDenied") || !strings.Contains(warning, "TriggerDenied") || strings.Contains(warning, "test-private-message") {
		t.Errorf("提示=%s", warning)
	}
	a.list = func(*fc.ListFunctionsRequest) (*fc.ListFunctionsOutput, error) {
		return &fc.ListFunctionsOutput{NextToken: ref("same")}, nil
	}
	if _, err := fakeManager(a).List(context.Background(), options().Regions, "scfproxy"); err == nil || !strings.Contains(err.Error(), "NextToken") {
		t.Fatalf("应拒绝重复分页标记: %v", err)
	}
}

func TestDeleteRechecksOwnershipAndDeletesAllTriggersFirst(t *testing.T) {
	for _, mode := range []string{"正常", "静态拒绝", "二次拒绝", "函数已消失", "列触发器时函数消失", "分页循环"} {
		t.Run(mode, func(t *testing.T) {
			var calls []string
			item := deploy.Result{Endpoint: deploy.Endpoint{Region: "cn-hangzhou", Function: functionName, URL: publicURL}, Description: "scfproxy"}
			if mode == "静态拒绝" {
				item.Description = "other"
			}
			a := &fakeAPI{
				get: func() (*fc.Function, error) {
					calls = append(calls, "get")
					f := managedFunction()
					if mode == "二次拒绝" {
						f.Description = ref("other")
					}
					if mode == "函数已消失" {
						return nil, sdkError(404, "FunctionNotFound")
					}
					return f, nil
				},
				triggers: func(page string) (*fc.ListTriggersOutput, error) {
					calls = append(calls, "list:"+page)
					if mode == "列触发器时函数消失" {
						return nil, sdkError(404, "FunctionNotFound")
					}
					if page == "" || mode == "分页循环" {
						return &fc.ListTriggersOutput{NextToken: ref("p2"), Triggers: []*fc.Trigger{trigger("first", "LATEST", "")}}, nil
					}
					return &fc.ListTriggersOutput{Triggers: []*fc.Trigger{{TriggerName: ref("second"), TriggerType: ref("timer")}}}, nil
				},
				deleteTrigger: func(name string) error {
					calls = append(calls, name)
					return sdkError(404, "TriggerNotFound")
				},
				deleteFunction: func() error {
					calls = append(calls, "delete")
					return sdkError(404, "FunctionNotFound")
				},
			}
			m := fakeManager(a)
			m.Factory = func(string) (API, error) {
				calls = append(calls, "factory")
				return a, nil
			}
			r := m.Delete(context.Background(), []deploy.Result{item}, "scfproxy")[0]
			want := map[string][]string{
				"正常":   {"factory", "get", "list:", "list:p2", "first", "second", "delete"},
				"静态拒绝": nil, "二次拒绝": {"factory", "get"}, "函数已消失": {"factory", "get"},
				"列触发器时函数消失": {"factory", "get", "list:"}, "分页循环": {"factory", "get", "list:", "list:p2"},
			}[mode]
			bad := mode == "静态拒绝" || mode == "二次拒绝" || mode == "分页循环"
			if !reflect.DeepEqual(calls, want) || (r.Err != nil) != bad || r.URL != publicURL {
				t.Fatalf("调用=%v，预期=%v，结果=%+v", calls, want, r)
			}
		})
	}
}

func TestManagerErrorSanitization(t *testing.T) {
	o := options()
	secretErr := sdkError(403, "Denied")
	safe := func(err error) {
		t.Helper()
		if err == nil || err.Error() != "阿里云 API 错误 Denied (RequestId: req)" {
			t.Errorf("错误=%v", err)
		}
	}
	m := &Manager{Factory: func(string) (API, error) { return nil, secretErr }}
	safe(deployOneForTest(t, m, o).Err)
	_, err := m.List(context.Background(), o.Regions, o.Prefix)
	safe(err)
	safe(m.Delete(context.Background(), []deploy.Result{{Endpoint: deploy.Endpoint{Region: "cn-hangzhou", Function: functionName},
		Description: "scfproxy"}}, o.Prefix)[0].Err)
	m = fakeManager(&fakeAPI{
		create: func(*fc.CreateFunctionInput) error { return secretErr },
		list:   func(*fc.ListFunctionsRequest) (*fc.ListFunctionsOutput, error) { return nil, secretErr },
	})
	safe(deployOneForTest(t, m, o).Err)
	_, err = m.List(context.Background(), o.Regions, o.Prefix)
	safe(err)
}

func TestPlanValidation(t *testing.T) {
	for _, tt := range []struct {
		memory, timeout int64
		concurrency     int
		cpu             float64
		bad             bool
	}{
		{128, 1, 200, .1, false}, {32768, 86400, 1, 16, false},
		{64, 1, 1, 0, true}, {129, 1, 1, 0, true}, {32832, 1, 1, 0, true},
		{128, 1, 0, 0, true}, {128, 1, 201, 0, true}, {128, 0, 1, 0, true},
		{128, 86401, 1, 0, true}, {128, 1, 1, .125, true},
	} {
		o := options()
		o.Memory, o.Timeout, o.MaxConcurrency = tt.memory, tt.timeout, tt.concurrency
		p, err := Plan(o, tt.cpu)
		if (err != nil) != tt.bad || !tt.bad && (len(p) != 1 || p[0].Function != functionName) {
			t.Errorf("%+v: 计划=%v，错误=%v", tt, p, err)
		}
	}
}

func TestDeleteRejectsInvalidAccessKeyAtEveryStep(t *testing.T) {
	steps := []string{"GetFunction", "ListTriggers", "DeleteTrigger", "DeleteFunction"}
	for i, step := range steps {
		t.Run(step, func(t *testing.T) {
			var calls []string
			check := func(call string) error {
				calls = append(calls, call)
				if call == step {
					return sdkError(404, "InvalidAccessKeyId.NotFound")
				}
				return nil
			}
			a := &fakeAPI{
				get: func() (*fc.Function, error) {
					return managedFunction(), check("GetFunction")
				},
				triggers: func(string) (*fc.ListTriggersOutput, error) {
					return &fc.ListTriggersOutput{Triggers: []*fc.Trigger{trigger("latest", "LATEST", publicURL)}}, check("ListTriggers")
				},
				deleteTrigger:  func(string) error { return check("DeleteTrigger") },
				deleteFunction: func() error { return check("DeleteFunction") },
			}
			item := deploy.Result{Endpoint: deploy.Endpoint{Region: "cn-hangzhou", Function: functionName, URL: publicURL}, Description: "scfproxy"}
			r := fakeManager(a).Delete(context.Background(), []deploy.Result{item}, "scfproxy")[0]
			if r.Err == nil || !strings.Contains(r.Err.Error(), "InvalidAccessKeyId.NotFound") {
				t.Errorf("应返回凭证错误，实际=%v", r.Err)
			}
			if !reflect.DeepEqual(calls, steps[:i+1]) {
				t.Errorf("调用=%v，预期=%v", calls, steps[:i+1])
			}
		})
	}
}

func TestDeployRejectsUnmanagedFunctionBeforeUpdate(t *testing.T) {
	for _, tt := range []struct {
		name         string
		code, config bool
	}{
		{"更新代码", true, false},
		{"更新配置", false, true},
		{"同时更新", true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o := options()
			o.UpdateCode, o.UpdateConfig = tt.code, tt.config
			var updates, creates int
			a := &fakeAPI{
				create: func(*fc.CreateFunctionInput) error { return sdkError(409, "FunctionAlreadyExists") },
				get: func() (*fc.Function, error) {
					f := managedFunction()
					f.Description = ref("other")
					f.LastUpdateStatus = ref("Successful")
					f.EnvironmentVariables = map[string]*string{"SCFPROXY_TOKEN": ref("test-existing-token")}
					return f, nil
				},
				update: func(*fc.UpdateFunctionInput) error {
					updates++
					return nil
				},
				createTrigger: func(*fc.CreateTriggerInput) (*fc.Trigger, error) {
					creates++
					return trigger("latest", "LATEST", publicURL), nil
				},
			}
			r := deployOneForTest(t, fakeManager(a), o)
			if r.Err == nil || !strings.Contains(r.Err.Error(), "归属") || updates != 0 || creates != 0 {
				t.Errorf("错误=%v，UpdateFunction=%d，CreateTrigger=%d", r.Err, updates, creates)
			}
		})
	}
}

func TestDeployReadyWithoutStateFields(t *testing.T) {
	for _, tt := range []struct {
		name         string
		code, config bool
	}{
		{"新建", false, false},
		{"仅更新代码", true, false},
		{"仅更新配置", false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o := options()
			o.UpdateCode, o.UpdateConfig = tt.code, tt.config
			updating := tt.code || tt.config
			wantGets := 1
			if updating {
				wantGets++ // 更新前还有一次归属复核。
			}
			gets, updates := 0, 0
			a := &fakeAPI{
				create: func(*fc.CreateFunctionInput) error {
					if updating {
						return sdkError(409, "FunctionAlreadyExists")
					}
					return nil
				},
				get: func() (*fc.Function, error) {
					gets++
					if gets > wantGets {
						return nil, errors.New("不应进入第二次等待轮询")
					}
					f := managedFunction()
					f.EnvironmentVariables = map[string]*string{"SCFPROXY_TOKEN": ref("test-existing-token")}
					return f, nil
				},
				update: func(*fc.UpdateFunctionInput) error {
					updates++
					return nil
				},
				triggers: func(string) (*fc.ListTriggersOutput, error) {
					return &fc.ListTriggersOutput{Triggers: []*fc.Trigger{trigger("latest", "LATEST", publicURL)}}, nil
				},
			}
			r := deployOneForTest(t, fakeManager(a), o)
			if r.Err != nil || r.URL != publicURL || gets != wantGets || (updates == 1) != updating ||
				r.Updated != tt.code || r.ConfigUpdated != tt.config {
				t.Fatalf("结果=%+v，GetFunction=%d，UpdateFunction=%d", r, gets, updates)
			}
		})
	}
}

func TestFunctionURLRelistsAfterTriggerLimitExceeded(t *testing.T) {
	for _, tt := range []struct {
		name  string
		found bool
	}{
		{"查到外网地址", true},
		{"未查到外网地址", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			original := sdkError(400, "LimitExceededError")
			lists := 0
			a := &fakeAPI{
				triggers: func(string) (*fc.ListTriggersOutput, error) {
					lists++
					if lists == 2 && tt.found {
						return &fc.ListTriggersOutput{Triggers: []*fc.Trigger{trigger("latest", "LATEST", publicURL)}}, nil
					}
					return &fc.ListTriggersOutput{}, nil
				},
				createTrigger: func(*fc.CreateTriggerInput) (*fc.Trigger, error) {
					return nil, original
				},
			}
			address, err := functionURL(context.Background(), a, functionName, true)
			if lists != 2 {
				t.Errorf("ListTriggers=%d，预期=2", lists)
			}
			if tt.found {
				if err != nil || address != publicURL {
					t.Fatalf("地址=%q，错误=%v", address, err)
				}
			} else if err != original || address != "" {
				t.Fatalf("应返回原始创建错误，地址=%q，错误=%v", address, err)
			}
			if isConflict(original) {
				t.Error("触发器数量限制不属于通用冲突")
			}
		})
	}
}
