package aliyun

import (
	"errors"
	"math"

	"github.com/zcw199604/scfproxy/internal/deploy"
)

var domesticRegions = []string{"cn-hangzhou", "cn-shanghai", "cn-beijing", "cn-shenzhen", "cn-chengdu", "cn-hongkong"}
var foreignRegions = []string{"ap-southeast-1", "ap-northeast-1", "ap-northeast-2", "eu-central-1", "us-east-1", "us-west-1"}

// ResolveRegions 解析阿里云地域组或显式地域列表。
func ResolveRegions(regions, area string) ([]string, error) {
	return deploy.ResolveRegionsWith(regions, area, domesticRegions, foreignRegions)
}

const cpuStep = 50

// AutoCPU 取不小于内存 GB 数一半的最小 0.05 vCPU 倍数。
func AutoCPU(memoryMB int64) float64 {
	return float64(autoCPUMilli(memoryMB)) / 1000
}

func autoCPUMilli(memoryMB int64) int64 {
	const stepDenominator = 2 * 1024 * cpuStep
	return max(cpuStep, ((memoryMB*1000+stepDenominator-1)/stepDenominator)*cpuStep)
}

func cpuMilli(memoryMB int64, cpu float64) (int64, error) {
	var milli int64
	if cpu == 0 {
		milli = autoCPUMilli(memoryMB)
	} else {
		if !(cpu >= 0.05 && cpu <= 16) {
			return 0, errors.New("cpu 必须在 0.05~16 之间")
		}
		milli = int64(math.Round(cpu * 1000))
		if float64(milli)/1000 != cpu || milli%cpuStep != 0 {
			return 0, errors.New("cpu 必须是 0.05 的倍数")
		}
	}
	if milli*1024 > memoryMB*1000 || milli*4096 < memoryMB*1000 {
		return 0, errors.New("cpu 与内存 GB 的比例必须在 1:4 到 1:1 之间")
	}
	return milli, nil
}
