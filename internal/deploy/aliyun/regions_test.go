package aliyun

import (
	"math"
	"reflect"
	"testing"
)

func TestRegions(t *testing.T) {
	domestic := []string{"cn-hangzhou", "cn-shanghai", "cn-beijing", "cn-shenzhen", "cn-chengdu", "cn-hongkong"}
	foreign := []string{"ap-southeast-1", "ap-northeast-1", "ap-northeast-2", "eu-central-1", "us-east-1", "us-west-1"}
	for area, want := range map[string][]string{"domestic": domestic, "foreign": foreign, "all": append(append([]string(nil), domestic...), foreign...)} {
		got, err := ResolveRegions("", area)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: 地域=%v，错误=%v", area, got, err)
		}
	}
}

func TestAutoCPU(t *testing.T) {
	if AutoCPU(128) != 0.1 || AutoCPU(256) != 0.15 || AutoCPU(32768) != 16 {
		t.Fatal("自动 CPU 取整错误")
	}
	for memory := int64(128); memory <= 32768; memory += 64 {
		got, err := cpuMilli(memory, AutoCPU(memory))
		if err != nil || got%50 != 0 || got*1024 > memory*1000 || got*4096 < memory*1000 ||
			got*2048 < memory*1000 || (got-50)*2048 >= memory*1000 {
			t.Fatalf("%dMB: milliCPU=%d，错误=%v", memory, got, err)
		}
	}
}

func TestExplicitCPU(t *testing.T) {
	for _, cpu := range []float64{0.15, 0.3, 0.6, 0.7} {
		if _, err := cpuMilli(768, cpu); (err != nil) != (cpu == 0.15) {
			t.Errorf("%g: %v", cpu, err)
		}
	}
	if _, err := cpuMilli(256, 0.15); err != nil {
		t.Fatal(err)
	}
	for _, cpu := range []float64{-1, 0.01, 0.151, 0.75, 16.05, math.NaN(), math.Inf(1)} {
		if _, err := cpuMilli(704, cpu); err == nil {
			t.Errorf("应拒绝 CPU %g", cpu)
		}
	}
}
