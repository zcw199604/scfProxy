package main

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zcw199604/scfproxy/internal/deploy"
)

func TestConcurrencyPlanDefaultsAndExplicitZero(t *testing.T) {
	t.Setenv("SCFPROXY_TOKEN", "local-test-token")
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	for _, name := range []string{"scf-server", "scf_bootstrap"} {
		h := &zip.FileHeader{Name: name}
		h.SetMode(0755)
		w, err := z.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write([]byte("test")); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "server.zip")
	if err := os.WriteFile(path, archive.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	for _, base := range [][]string{
		{"deploy", "-r", "ap-guangzhou"},
		{"deploy", "-r", "ap-guangzhou", "--update-config"},
		{"pool", "init", "--regions", "ap-shanghai,ap-beijing"},
		{"pool", "replenish", "--regions", "ap-shanghai,ap-beijing"},
		{"pool", "rotate", "--regions", "ap-shanghai,ap-beijing"},
	} {
		for _, value := range []string{"default", "0"} {
			args := append(append([]string{}, base...), "--package", path)
			want := "10"
			if value == "0" {
				args = append(args, "--max-concurrency", "0")
				want = "0"
			}
			var out bytes.Buffer
			err := run(context.Background(), args, strings.NewReader(""), &out, false)
			// 非交互拒绝确认，确保此测试永不调用云API。
			if err == nil || !strings.Contains(err.Error(), "--yes") {
				t.Fatalf("%v: %v", args, err)
			}
			label := "max-concurrency="
			if base[0] == "pool" {
				label = "单实例并发="
			}
			if !strings.Contains(out.String(), label+want) {
				t.Fatalf("%v: %s", args, out.String())
			}
		}
	}
}

func TestFunctionMemoryDefaultsTo64MB(t *testing.T) {
	for _, args := range [][]string{{"deploy", "-h"}, {"pool", "init", "-h"}, {"pool", "replenish", "-h"}, {"pool", "rotate", "-h"}} {
		var out bytes.Buffer
		if err := run(context.Background(), args, strings.NewReader(""), &out, false); err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(`-memory int\n[^\n]*\(default 64\)`).MatchString(out.String()) {
			t.Errorf("%v 的memory默认值不是64MB: %s", args, out.String())
		}
	}
}

func TestInstanceConcurrencyDefaultsTo10(t *testing.T) {
	for _, args := range [][]string{{"deploy", "-h"}, {"pool", "init", "-h"}, {"pool", "replenish", "-h"}, {"pool", "rotate", "-h"}} {
		var out bytes.Buffer
		if err := run(context.Background(), args, strings.NewReader(""), &out, false); err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(`-max-concurrency int\n[^\n]*\(default 10\)`).MatchString(out.String()) {
			t.Errorf("%v 的默认并发不是10", args)
		}
	}
}

func TestHelpDoesNotReadCredentialsOrCallCloud(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"deploy", "-h"}, {"list", "-h"}, {"delete", "-h"}, {"check", "-h"}, {"bench", "-h"}, {"concurrency", "-h"}, {"gen-token", "-h"}} {
		var out bytes.Buffer
		if err := run(context.Background(), args, strings.NewReader(""), &out, false); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if out.Len() == 0 {
			t.Fatalf("%v 未输出帮助", args)
		}
	}
}
func TestGenTokenAndConfirmation(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"gen-token"}, strings.NewReader(""), &out, false); err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(out.String())
	if len(token) != 64 {
		t.Fatalf("token长度=%d", len(token))
	}
	if err := confirm(strings.NewReader("yes\n"), &out, false, false); err == nil {
		t.Fatal("非交互必须显式yes flag")
	}
	if err := confirm(strings.NewReader("no\n"), &out, true, false); err == nil {
		t.Fatal("未确认不能继续")
	}
	if err := confirm(strings.NewReader("yes\n"), &out, true, false); err != nil {
		t.Fatal(err)
	}
}

type fakeCloudManager struct {
	options deploy.Options
	regions []string
	items   []deploy.Result
	deleted bool
}

func (m *fakeCloudManager) Deploy(_ context.Context, o deploy.Options) ([]deploy.Result, error) {
	m.options = o
	return nil, nil
}
func (m *fakeCloudManager) List(_ context.Context, regions []string, _ string) ([]deploy.Result, error) {
	m.regions = regions
	return m.items, nil
}
func (m *fakeCloudManager) Delete(_ context.Context, items []deploy.Result, _ string) []deploy.Result {
	m.deleted = true
	return items
}

func installCloudManager(t *testing.T) (*fakeCloudManager, *string, *float64) {
	t.Helper()
	manager := &fakeCloudManager{}
	var provider string
	var cpu float64
	old := newCloudManager
	t.Cleanup(func() { newCloudManager = old })
	newCloudManager = func(p string, c float64, _, _ time.Duration) (cloudManager, error) {
		provider, cpu = p, c
		return manager, nil
	}
	return manager, &provider, &cpu
}

func providerTestPackage(t *testing.T) string {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, name := range []string{"scf-server", "scf_bootstrap"} {
		h := &zip.FileHeader{Name: name}
		h.SetMode(0755)
		w, err := z.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("test")); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "server.zip")
	if err := os.WriteFile(path, b.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDeployProviderPlans(t *testing.T) {
	t.Setenv("SCFPROXY_TOKEN", "local-test-token")
	path := providerTestPackage(t)
	for _, tt := range []struct {
		provider, region, runtime, plan string
		memory, timeout                 int64
		cpu                             float64
		args                            []string
	}{
		{"tencent", "ap-guangzhou", "Go1", "部署计划: runtime=Go1 timeout=900s idle-timeout=600s memory=64MB max-concurrency=10 update-code=false update-config=false 共1个函数", 64, 900, 0, nil},
		{"aliyun", "cn-hangzhou", "custom.debian12", "部署计划: provider=aliyun runtime=custom.debian12 timeout=3600s memory=128MB cpu=0.1 max-concurrency=10 update-code=false update-config=false 共1个函数", 128, 3600, .1, []string{"--provider", "aliyun"}},
		{"aliyun", "cn-hangzhou", "custom.debian12", "部署计划: provider=aliyun runtime=custom.debian12 timeout=3600s memory=256MB cpu=0.15 max-concurrency=10 update-code=false update-config=false 共1个函数", 256, 3600, .15, []string{"--provider", "aliyun", "--memory", "256"}},
	} {
		t.Run(tt.plan, func(t *testing.T) {
			manager, provider, cpu := installCloudManager(t)
			outPath := filepath.Join(t.TempDir(), "endpoints.txt")
			args := append([]string{"deploy", "-r", tt.region, "--package", path, "-o", outPath, "--yes"}, tt.args...)
			var out bytes.Buffer
			if err := run(context.Background(), args, strings.NewReader(""), &out, false); err != nil {
				t.Fatal(err)
			}
			want := tt.plan + "\n  " + tt.region + " scfproxy-" + tt.region + "-1\n汇总: 成功0 失败0，输出 " + outPath + "\n"
			if out.String() != want {
				t.Fatalf("输出=%q，预期=%q", out.String(), want)
			}
			o := manager.options
			if *provider != tt.provider || *cpu != tt.cpu || o.Runtime != tt.runtime || o.Memory != tt.memory ||
				o.Timeout != tt.timeout || o.MaxConcurrency != 10 || (tt.provider == "tencent" && o.IdleTimeout != 600) {
				t.Fatal("部署参数不匹配")
			}
		})
	}
}

func TestProviderRejectsFlagsBeforeFactory(t *testing.T) {
	t.Setenv("SCFPROXY_TOKEN", "local-test-token")
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"deploy", "--provider", "aliyun", "--fixed-ip=false"}, "fixed-ip"},
		{[]string{"deploy", "--provider", "aliyun", "--eip-timeout", "3m"}, "eip-timeout"},
		{[]string{"deploy", "--provider", "aliyun", "--idle-timeout", "0"}, "idle-timeout"},
		{[]string{"deploy", "--provider", "aliyun", "--max-concurrency", "0"}, "max-concurrency"},
		{[]string{"deploy", "--cpu", "0"}, "cpu"},
		{[]string{"list", "--provider", "foo"}, "provider"},
	} {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			_, provider, _ := installCloudManager(t)
			args := append(append([]string(nil), tt.args...), "-r", "cn-hangzhou")
			err := run(context.Background(), args, strings.NewReader(""), &bytes.Buffer{}, false)
			if err == nil || !strings.Contains(err.Error(), tt.want) || *provider != "" {
				t.Fatalf("错误=%v，工厂 provider=%q", err, *provider)
			}
		})
	}
}

func TestAliyunListAndDelete(t *testing.T) {
	manager, provider, _ := installCloudManager(t)
	var count uint64 = 10
	item := deploy.Result{Endpoint: deploy.Endpoint{Region: "cn-hangzhou", Function: "scfproxy-cn-hangzhou-1", URL: "wss://fc.example.test"},
		Status: "Active", Description: "scfproxy", MaxConcurrency: &count}
	manager.items = []deploy.Result{item}
	base := []string{"--provider", "aliyun", "-a", "domestic"}
	var out bytes.Buffer
	if err := run(context.Background(), append([]string{"list"}, base...), strings.NewReader(""), &out, false); err != nil {
		t.Fatal(err)
	}
	if *provider != "aliyun" || strings.Join(manager.regions, ",") != "cn-hangzhou,cn-shanghai,cn-beijing,cn-shenzhen,cn-chengdu,cn-hongkong" {
		t.Fatalf("provider=%q，地域=%v", *provider, manager.regions)
	}
	line := "cn-hangzhou\tscfproxy-cn-hangzhou-1\tActive\twss://fc.example.test\t出口IP=\t单实例并发=10\n"
	if out.String() != line+"共1个匹配函数\n" {
		t.Fatalf("列表输出=%q", out.String())
	}
	path := filepath.Join(t.TempDir(), "endpoints.txt")
	if err := os.WriteFile(path, []byte("# cn-hangzhou scfproxy-cn-hangzhou-1\nwss://fc.example.test\nws://keep.example.test\n"), 0644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	args := append(append([]string{"delete"}, base...), "--yes", "-o", path)
	if err := run(context.Background(), args, strings.NewReader(""), &out, false); err != nil {
		t.Fatal(err)
	}
	want := line + "以上1个函数将被删除（仅匹配前缀且Description=scfproxy）。\n已删除 cn-hangzhou scfproxy-cn-hangzhou-1\n汇总: 删除成功1 失败0\n"
	if !manager.deleted || out.String() != want {
		t.Fatalf("删除输出=%q", out.String())
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "ws://keep.example.test\n" {
		t.Fatalf("endpoints=%q，错误=%v", b, err)
	}
}

func TestDeployProviderHelpShowsAliyunDefaults(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"deploy", "-h"}, strings.NewReader(""), &out, false); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile("-provider string\n[^\n]*阿里云默认 runtime=custom.debian12、memory=128MB、timeout=3600s、max-concurrency=10").MatchString(out.String()) {
		t.Error("--provider 帮助缺少阿里云默认值")
	}
}
