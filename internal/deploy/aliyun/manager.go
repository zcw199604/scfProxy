package aliyun

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	fc "github.com/alibabacloud-go/fc-20230330/v4/client"
	"github.com/alibabacloud-go/tea/dara"

	"github.com/zcw199604/scfproxy/internal/deploy"
)

// Manager 管理 FC 3.0 函数及触发器。
type Manager struct {
	Factory
	CPU                       float64
	PollInterval, WaitTimeout time.Duration
}

// Plan 校验阿里云部署参数并生成函数清单。
func Plan(o deploy.Options, cpu float64) ([]deploy.Endpoint, error) {
	plan, _, err := planDeployment(o, cpu)
	return plan, err
}

func planDeployment(o deploy.Options, cpu float64) ([]deploy.Endpoint, int64, error) {
	if o.FixedIP {
		return nil, 0, errors.New("阿里云不支持 --fixed-ip")
	}
	if o.Memory < 128 || o.Memory > 32768 || o.Memory%64 != 0 {
		return nil, 0, errors.New("memory 必须在 128~32768MB 之间且为 64 的倍数")
	}
	if o.MaxConcurrency < 1 || o.MaxConcurrency > 200 {
		return nil, 0, errors.New("max-concurrency 必须在 1~200 之间")
	}
	if o.Timeout < 1 || o.Timeout > 86400 {
		return nil, 0, errors.New("timeout 必须在 1~86400 秒之间")
	}
	if len(o.Regions) == 0 || o.Count < 1 {
		return nil, 0, errors.New("至少指定一个地域，且数量必须大于0")
	}
	if o.Runtime == "" || o.Concurrency < 1 {
		return nil, 0, errors.New("runtime 或 concurrency 无效")
	}
	milli, err := cpuMilli(o.Memory, cpu)
	if err != nil {
		return nil, 0, err
	}
	var out []deploy.Endpoint
	for _, region := range o.Regions {
		for i := 1; i <= o.Count; i++ {
			name, err := deploy.FunctionName(o.Prefix, region, i)
			if err != nil {
				return nil, 0, err
			}
			out = append(out, deploy.Endpoint{Region: region, Function: name})
		}
	}
	return out, milli, nil
}

func (m *Manager) Deploy(ctx context.Context, o deploy.Options) ([]deploy.Result, error) {
	plan, milli, err := planDeployment(o, m.CPU)
	if err != nil {
		return nil, err
	}
	if o.Token == "" {
		return nil, errors.New("缺少 SCFPROXY_TOKEN，请先运行 scfproxy gen-token")
	}
	if len(o.Package) == 0 {
		return nil, errors.New("代码包为空，请先 make package-server")
	}
	zip := base64.StdEncoding.EncodeToString(o.Package)
	results := make([]deploy.Result, len(plan))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for i := 0; i < min(o.Concurrency, len(plan)); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				results[i] = m.deployOne(ctx, o, plan[i], milli, zip)
			}
		}()
	}
	for i := range plan {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return results, nil
}

func goMemLimit(memory int64) *string {
	return ref(fmt.Sprintf("%dMiB", memory*5/8))
}

func getFunction(ctx context.Context, api API, name string) (*fc.Function, error) {
	resp, err := api.GetFunctionWithContext(ctx, ref(name), &fc.GetFunctionRequest{}, nil, &dara.RuntimeOptions{})
	if err != nil {
		return nil, err
	}
	if resp == nil || resp.Body == nil {
		return nil, errors.New("GetFunction 返回空响应")
	}
	return resp.Body, nil
}

func (m *Manager) deployOne(ctx context.Context, o deploy.Options, e deploy.Endpoint, milli int64, zip string) (result deploy.Result) {
	result = deploy.Result{Endpoint: e, Description: "scfproxy"}
	defer func() { result.Err = sanitize(result.Err) }()
	api, err := m.Factory(e.Region)
	if err != nil {
		result.Err = err
		return
	}
	body := &fc.CreateFunctionInput{
		FunctionName: ref(e.Function), Description: ref("scfproxy"),
		Runtime: ref(o.Runtime), Handler: ref("index.handler"),
		Code:                &fc.InputCodeLocation{ZipFile: ref(zip)},
		CustomRuntimeConfig: &fc.CustomRuntimeConfig{Command: []*string{ref("/code/scf-server")}, Port: ref(int32(9000))},
		MemorySize:          ref(int32(o.Memory)), Cpu: ref(float32(milli) / 1000), DiskSize: ref(int32(512)),
		InstanceConcurrency: ref(int32(o.MaxConcurrency)), Timeout: ref(int32(o.Timeout)), InternetAccess: ref(true),
		EnvironmentVariables: map[string]*string{"SCFPROXY_TOKEN": ref(o.Token), "GOMEMLIMIT": goMemLimit(o.Memory)},
		Tags:                 []*fc.Tag{{Key: ref("managed-by"), Value: ref("scfproxy")}},
	}
	var existingToken string
	_, err = api.CreateFunctionWithContext(ctx, &fc.CreateFunctionRequest{Body: body}, nil, &dara.RuntimeOptions{})
	if err != nil {
		if !isConflict(err) {
			result.Err = err
			return
		}
		current, getErr := getFunction(ctx, api, e.Function)
		if getErr != nil {
			result.Err = err
			return
		}
		if !deploy.Managed(value(current.FunctionName), value(current.Description), o.Prefix) {
			result.Err = errors.New("拒绝部署：函数前缀或 Description 归属不匹配")
			return
		}
		result.Existed = true
		existingToken = value(current.EnvironmentVariables["SCFPROXY_TOKEN"])
		if o.UpdateCode || o.UpdateConfig {
			if err = updateFunction(ctx, api, e.Function, current, body, o); err != nil {
				result.Err = err
				return
			}
			result.Updated, result.ConfigUpdated = o.UpdateCode, o.UpdateConfig
		}
	}
	current, err := m.waitActive(ctx, api, e.Function, result.Updated || result.ConfigUpdated, o.Token, existingToken)
	if err != nil {
		result.Err = err
		return
	}
	if !deploy.Managed(value(current.FunctionName), value(current.Description), o.Prefix) {
		result.Err = errors.New("拒绝读取或补建触发器：函数前缀或 Description 归属不匹配")
		return
	}
	result.Status = "Active"
	result.URL, result.Err = functionURL(ctx, api, e.Function, !result.Updated)
	return
}

func updateFunction(ctx context.Context, api API, name string, current *fc.Function, create *fc.CreateFunctionInput, o deploy.Options) error {
	if value(current.EnvironmentVariables["SCFPROXY_TOKEN"]) == "" {
		return errors.New("拒绝更新：函数详情缺少 SCFPROXY_TOKEN")
	}
	// SDK 会序列化环境变量和层，必须显式带回原值。
	update := &fc.UpdateFunctionInput{
		EnvironmentVariables: maps.Clone(current.EnvironmentVariables),
		Layers:               make([]*string, 0, len(current.Layers)),
	}
	for _, layer := range current.Layers {
		if layer == nil || value(layer.Arn) == "" {
			return errors.New("拒绝更新：函数详情中的层缺少 ARN")
		}
		update.Layers = append(update.Layers, layer.Arn)
	}
	if o.UpdateCode {
		update.Code = create.Code
	}
	if o.UpdateConfig {
		update.MemorySize, update.Cpu, update.InstanceConcurrency = create.MemorySize, create.Cpu, create.InstanceConcurrency
		update.EnvironmentVariables["GOMEMLIMIT"] = create.EnvironmentVariables["GOMEMLIMIT"]
	}
	_, err := api.UpdateFunctionWithContext(ctx, ref(name), &fc.UpdateFunctionRequest{Body: update}, nil, &dara.RuntimeOptions{})
	return err
}

func (m *Manager) waitActive(ctx context.Context, api API, name string, updated bool, token, existingToken string) (*fc.Function, error) {
	timeout := m.WaitTimeout
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}
	interval := m.PollInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		f, err := getFunction(ctx, api, name)
		if ctx.Err() != nil {
			return nil, fmt.Errorf("等待函数 Active 超时或取消: %w", ctx.Err())
		}
		if err != nil {
			return nil, err
		}
		state, updateStatus := value(f.State), value(f.LastUpdateStatus)
		if strings.Contains(strings.ToLower(state), "fail") {
			return nil, fmt.Errorf("函数状态失败: %s", redactReason(value(f.StateReason), token, existingToken, value(f.EnvironmentVariables["SCFPROXY_TOKEN"])))
		}
		if updated && updateStatus == "Failed" {
			return nil, fmt.Errorf("函数更新失败: %s", redactReason(value(f.LastUpdateStatusReason), token, existingToken, value(f.EnvironmentVariables["SCFPROXY_TOKEN"])))
		}
		// ZIP 部署的自定义运行时函数同步生效，平台会省略这两个状态字段。
		if (state == "" || state == "Active") && (!updated || updateStatus == "" || updateStatus == "Successful") {
			return f, nil
		}
		if state == "Inactive" && !updated {
			return nil, errors.New("函数处于 Inactive，请使用 --update-code 重新部署")
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("等待函数 Active 超时或取消: %w", ctx.Err())
		case <-timer.C:
		}
	}
}

func redactReason(reason string, tokens ...string) string {
	sort.Slice(tokens, func(i, j int) bool { return len(tokens[i]) > len(tokens[j]) })
	for _, token := range tokens {
		if token != "" {
			reason = strings.ReplaceAll(reason, token, "[已隐藏]")
		}
	}
	return deploy.Redact(reason)
}

func listAllTriggers(ctx context.Context, api API, name string) ([]*fc.Trigger, error) {
	req := &fc.ListTriggersRequest{Limit: ref(int32(100))}
	seen := make(map[string]bool)
	var all []*fc.Trigger
	for {
		resp, err := api.ListTriggersWithContext(ctx, ref(name), req, nil, &dara.RuntimeOptions{})
		if err != nil {
			return nil, err
		}
		if resp == nil || resp.Body == nil {
			return nil, errors.New("ListTriggers 返回空响应")
		}
		all = append(all, resp.Body.Triggers...)
		next := value(resp.Body.NextToken)
		if next == "" {
			return all, nil
		}
		if seen[next] {
			return nil, errors.New("ListTriggers 返回重复的 NextToken")
		}
		seen[next] = true
		req.NextToken = resp.Body.NextToken
	}
}

func triggerURL(t *fc.Trigger) (string, error) {
	if t == nil || t.HttpTrigger == nil {
		return "", errors.New("触发器未返回有效外网地址")
	}
	return deploy.WSURL(value(t.HttpTrigger.UrlInternet))
}

func findURL(triggers []*fc.Trigger) string {
	var fallback string
	for _, t := range triggers {
		if t == nil || value(t.TriggerType) != "http" {
			continue
		}
		address, err := triggerURL(t)
		if err != nil {
			continue
		}
		if value(t.Qualifier) == "LATEST" {
			return address
		}
		if fallback == "" {
			fallback = address
		}
	}
	return fallback
}

func functionURL(ctx context.Context, api API, name string, create bool) (string, error) {
	triggers, err := listAllTriggers(ctx, api, name)
	if err != nil {
		return "", err
	}
	if address := findURL(triggers); address != "" {
		return address, nil
	}
	if !create {
		return "", errors.New("未找到带有效外网地址的 HTTP 函数 URL 触发器")
	}
	req := &fc.CreateTriggerRequest{Body: &fc.CreateTriggerInput{
		TriggerName: ref("scfproxy-ws"), TriggerType: ref("http"), Qualifier: ref("LATEST"),
		TriggerConfig: ref(`{"authType":"anonymous","methods":["GET"],"disableURLInternet":false}`),
	}}
	resp, err := api.CreateTriggerWithContext(ctx, ref(name), req, nil, &dara.RuntimeOptions{})
	if err == nil {
		if resp == nil {
			return "", errors.New("CreateTrigger 返回空响应")
		}
		return triggerURL(resp.Body)
	}
	code, _, _, _ := errorInfo(err)
	if isConflict(err) || code == "LimitExceededError" {
		triggers, listErr := listAllTriggers(ctx, api, name)
		if listErr != nil {
			if code == "LimitExceededError" {
				return "", err
			}
			return "", listErr
		}
		if address := findURL(triggers); address != "" {
			return address, nil
		}
	}
	return "", err
}

func (m *Manager) List(ctx context.Context, regions []string, prefix string) ([]deploy.Result, error) {
	if err := deploy.ValidatePrefix(prefix); err != nil {
		return nil, err
	}
	var results []deploy.Result
	for _, region := range regions {
		api, err := m.Factory(region)
		if err != nil {
			return nil, sanitize(err)
		}
		req := &fc.ListFunctionsRequest{Prefix: ref(prefix + "-"), FcVersion: ref("v3"), Limit: ref(int32(100))}
		seen := make(map[string]bool)
		for {
			resp, err := api.ListFunctionsWithContext(ctx, req, nil, &dara.RuntimeOptions{})
			if err != nil {
				return nil, sanitize(err)
			}
			if resp == nil || resp.Body == nil {
				return nil, errors.New("ListFunctions 返回空响应")
			}
			for _, f := range resp.Body.Functions {
				if f != nil && deploy.Managed(value(f.FunctionName), value(f.Description), prefix) {
					results = append(results, listItem(ctx, api, region, f))
				}
			}
			next := value(resp.Body.NextToken)
			if next == "" {
				break
			}
			if seen[next] {
				return nil, errors.New("ListFunctions 返回重复的 NextToken")
			}
			seen[next] = true
			req.NextToken = resp.Body.NextToken
		}
	}
	return results, nil
}

func listItem(ctx context.Context, api API, region string, f *fc.Function) deploy.Result {
	item := deploy.Result{
		Endpoint:    deploy.Endpoint{Region: region, Function: value(f.FunctionName)},
		Description: value(f.Description), Status: "-",
	}
	detail, getErr := getFunction(ctx, api, item.Function)
	if getErr == nil {
		if state := value(detail.State); state != "" {
			item.Status = state
		}
		if detail.InstanceConcurrency != nil {
			item.MaxConcurrency = ref(uint64(*detail.InstanceConcurrency))
		}
	}
	address, urlErr := functionURL(ctx, api, item.Function, false)
	item.URL = address
	item.URLWarning = errors.Join(sanitize(getErr), sanitize(urlErr))
	return item
}

func (m *Manager) Delete(ctx context.Context, items []deploy.Result, prefix string) []deploy.Result {
	out := make([]deploy.Result, len(items))
	copy(out, items)
	for i := range out {
		out[i].Err = sanitize(m.deleteOne(ctx, out[i], prefix))
		out[i].URLWarning = sanitize(out[i].URLWarning)
	}
	return out
}

func (m *Manager) deleteOne(ctx context.Context, item deploy.Result, prefix string) error {
	if err := deploy.ValidatePrefix(prefix); err != nil {
		return err
	}
	if !deploy.Managed(item.Function, item.Description, prefix) {
		return errors.New("拒绝删除不匹配前缀和描述的函数")
	}
	api, err := m.Factory(item.Region)
	if err != nil {
		return err
	}
	current, err := getFunction(ctx, api, item.Function)
	if err != nil {
		if isNotFound(err) {
			return nil
		}
		return err
	}
	if !deploy.Managed(value(current.FunctionName), value(current.Description), prefix) {
		return errors.New("删除前函数归属复核不匹配")
	}
	triggers, err := listAllTriggers(ctx, api, item.Function)
	if err != nil {
		if isNotFound(err) {
			return nil
		}
		return err
	}
	for _, t := range triggers {
		if t == nil || value(t.TriggerName) == "" {
			return errors.New("ListTriggers 返回的触发器缺少名称")
		}
		if _, err = api.DeleteTriggerWithContext(ctx, ref(item.Function), t.TriggerName, nil, &dara.RuntimeOptions{}); err != nil && !isNotFound(err) {
			return err
		}
	}
	_, err = api.DeleteFunctionWithContext(ctx, ref(item.Function), nil, &dara.RuntimeOptions{})
	if isNotFound(err) {
		return nil
	}
	return err
}
