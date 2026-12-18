package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/common"
	tchttp "github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/common/http"
	"github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/common/profile"
)

type hkCloudConfig struct{ instance, id, key string }

func hkCloudConfigFromEnv() hkCloudConfig {
	return hkCloudConfig{os.Getenv("HK_LIGHTHOUSE_INSTANCE_ID"), os.Getenv("HK_LIGHTHOUSE_SECRET_ID"), os.Getenv("HK_LIGHTHOUSE_SECRET_KEY")}
}

func (c hkCloudConfig) enabled() bool { return c != (hkCloudConfig{}) }

// Do not fall back to ambient credentials or any credentials used for captcha.
func (c hkCloudConfig) quota(ctx context.Context, now time.Time) (hkReading, bool) {
	if !strings.HasPrefix(c.instance, "lhins-") || c.id == "" || c.key == "" {
		return hkReading{}, false
	}
	p := profile.NewClientProfile()
	p.HttpProfile.Endpoint = "lighthouse.tencentcloudapi.com"
	p.HttpProfile.ReqTimeout = 7
	p.DisableRegionBreaker = true
	client := common.NewCommonClient(common.NewCredential(c.id, c.key), "ap-hongkong", p)
	return queryHKQuota(ctx, client, c.instance, now)
}

func queryHKQuota(ctx context.Context, client *common.Client, instance string, now time.Time) (hkReading, bool) {
	req := tchttp.NewCommonRequest("lighthouse", "2020-03-24", "DescribeInstancesTrafficPackages")
	req.SetContext(ctx)
	if req.SetActionParameters(map[string]any{"InstanceIds": []string{instance}}) != nil {
		return hkReading{}, false
	}
	res := tchttp.NewCommonResponse()
	if client.Send(req, res) != nil {
		return hkReading{}, false
	}
	return hkQuotaReading(res.GetBody(), instance, now)
}

// Bytes and UTC timestamps, not a calendar month. Ignore stale packages at rollover.
func hkQuotaReading(data []byte, instance string, now time.Time) (hkReading, bool) {
	var body struct {
		Response struct {
			InstanceTrafficPackageSet []struct {
				InstanceId        string
				TrafficPackageSet []struct {
					StartTime, EndTime                                                         time.Time
					TrafficUsed, TrafficPackageTotal, TrafficPackageRemaining, TrafficOverflow *uint64
				}
			}
		}
	}
	var r hkReading
	if json.Unmarshal(data, &body) != nil {
		return r, false
	}
	for _, host := range body.Response.InstanceTrafficPackageSet {
		if host.InstanceId != instance {
			continue
		}
		for _, p := range host.TrafficPackageSet {
			if p.StartTime.IsZero() || now.Before(p.StartTime) || now.Unix() > p.EndTime.Unix() {
				continue
			}
			if r.key != "" || p.TrafficUsed == nil || p.TrafficPackageTotal == nil || *p.TrafficPackageTotal == 0 || p.TrafficPackageRemaining == nil || *p.TrafficPackageRemaining > *p.TrafficPackageTotal || p.TrafficOverflow == nil {
				return hkReading{}, false
			}
			ratio := float64(*p.TrafficUsed) / float64(*p.TrafficPackageTotal)
			r.key = "quota"
			if ratio >= .95 || *p.TrafficOverflow > 0 {
				r.level = 2
			} else if ratio >= .85 {
				r.level = 1
			}
			gib := func(b *uint64) float64 { return float64(*b) / (1 << 30) }
			end := p.EndTime.In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04:05")
			r.detail = fmt.Sprintf("腾讯云本期流量包 %.1f%%：已用 %.2f / %.2f GiB，剩余 %.2f GiB，超额 %.2f GiB；周期结束 %s（北京时间）", ratio*100, gib(p.TrafficUsed), gib(p.TrafficPackageTotal), gib(p.TrafficPackageRemaining), gib(p.TrafficOverflow), end)
		}
	}
	return r, r.key != ""
}

func (s *SecurityAlertService) hkQuota(ctx context.Context, now time.Time, cloud hkCloudConfig, pulse hkResult) []hkReading {
	claimed, err := s.claimSweep(ctx, "sweep:hk_quota", time.Hour)
	if err != nil {
		slog.Warn("[HK] quota claim failed", "error", err)
	}
	if !claimed {
		return nil
	}
	if quota, ok := cloud.quota(ctx, now); ok {
		return []hkReading{{"meter", 0, "腾讯云流量包查询已恢复"}, quota}
	}
	// Missing readings are not zero. Report the fallback in the meter incident only.
	detail := "腾讯云流量包查询失败，请核对 CAM 授权和实例；"
	if pulse.ok {
		detail += "网卡近 31 天出站估算（非账单）" + []string{"低于 85%", "达到 85%", "达到 95%"}[pulse.levels["traffic"]]
	} else {
		detail += "网卡估算也不可用"
	}
	level := 1
	if pulse.levels["traffic"] == 2 {
		level = 2
	}
	return []hkReading{{"meter", level, detail}}
}
