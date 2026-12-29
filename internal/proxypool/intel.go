// intel.go 出口归属情报（借鉴 ardeyouxipianyi/workbuddy2api-hub 的 wb_ipintel.py）。
//
// 代理池原来只记「走哪个代理」，不记「这个出口是什么网络」。排查 11140 / 封禁类问题时
// 这两件事要分开：是某个号的行为触发，还是同一个机房的多个出口一起被降权——后者只能
// 从出口画像看出来（多个不同账号、不同出口、同一个 ASN/机房）。
//
// 通过 HTTPS 查询 ipwho.is，防止代理节点在明文 HTTP 上中间人篡改出口元数据。
// ipwho.is 不提供住宅/机房布尔标志，因此只对明确属于云/机房/托管商的 ISP/Org
// 启发式标为 datacenter，其余保持空值（未知），绝不猜成住宅；ISP/ASN 一并存下来
// 给运维自己判。查询失败记 unknown（空值）——一个查不到归属的代理照样能跑流量。
//
// 两条约束：
//   - **经被描述的那个代理去查**：查询的意义就是「这个代理的出口是谁」，直连查到的永远是
//     网关自己的 IP（每个节点都显示同一个地址），还把网关的真实 IP 报给了第三方；
//   - 由 features.proxy_exit_lookup 控制（热生效，缺省开启）：每个节点每 6 小时一次
//     第三方请求，不想让代理节点访问 ipwho.is 时显式写 false。
//
// 画像是启发式的观测数据，不参与健康判定或冷却；只有用户显式选择「按地区自动分配」
// 时才把国家/省级地区当作分池条件，查不到归属的节点归「未知地区」不参与分配。
// 港澳台新按国家/地区级分组：上游对这些地方的 region 会给出区/县/英文名，
// 按省级拆会把同一个地区拆成多个组。
package proxypool

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// intelURL 使用免 key 的 HTTPS 接口一次查询退出 IP 与其归属，避免代理节点 MITM 篡改。
// var 而非 const：包内测试指向本地 httptest 服务，不碰外网。
var intelURL = "https://ipwho.is/"

// intelTTL 出口画像的缓存时长：出口 IP 不会天天换，但换机房/换节点是常事；太短会把
// 每次健康探测都变成两次请求，太长则换出口后一直显示旧画像。
const intelTTL = 6 * time.Hour

// ExitInfo 一个出口的画像。每个字段都可能为空，空 = 不知道，不等于「没问题」。
type ExitInfo struct {
	IP          string `json:"ip,omitempty"`
	Country     string `json:"country,omitempty"`
	CountryCode string `json:"country_code,omitempty"`
	// Region / City 省级地区与城市，界面按「国家 + 地区」自动分组。
	Region string `json:"region,omitempty"`
	City   string `json:"city,omitempty"`
	// Kind 地址类型：datacenter（能从 ISP/Org 明确识别机房/云商时）；空 = 未知。
	Kind string    `json:"ip_type,omitempty"`
	ISP  string    `json:"isp,omitempty"`
	ASN  string    `json:"asn,omitempty"`
	At   time.Time `json:"at,omitempty"`
}

// regionCountryLabel 这些地区面积小、上游的省级字段实际是区/县或英文名，按国家级
// 分组更稳定；同时把国家名统一成面板常用的写法。
func regionCountryLabel(cc string) (string, bool) {
	switch strings.ToUpper(strings.TrimSpace(cc)) {
	case "HK":
		return "香港", true
	case "MO":
		return "澳门", true
	case "TW":
		return "台湾", true
	case "SG":
		return "新加坡", true
	default:
		return "", false
	}
}

// RegionKey 出口所属地区的分组键：国家码 + 省级地区。缺国家码时退回国家名，
// 两者都没有时退回空串（前端归为「未知地区」，不参与按地区自动分配）。
func (e ExitInfo) RegionKey() string {
	cc := strings.ToUpper(strings.TrimSpace(e.CountryCode))
	country := strings.TrimSpace(e.Country)
	region := strings.TrimSpace(e.Region)
	if _, ok := regionCountryLabel(cc); ok {
		return cc
	}
	switch {
	case cc != "" && region != "":
		return cc + "|" + region
	case cc != "":
		return cc
	case country != "" && region != "":
		return country + "|" + region
	case country != "":
		return country
	default:
		return ""
	}
}

// RegionLabel 地区显示名：「中国 广东」或「中国」；未知时为「未知地区」。
func (e ExitInfo) RegionLabel() string {
	cc := strings.ToUpper(strings.TrimSpace(e.CountryCode))
	country := strings.TrimSpace(e.Country)
	region := strings.TrimSpace(e.Region)
	if label, ok := regionCountryLabel(cc); ok {
		country = label
		region = ""
	}
	parts := make([]string, 0, 2)
	for _, s := range []string{country, region} {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		if cc != "" {
			return cc
		}
		return "未知地区"
	}
	return strings.Join(parts, " ")
}

// fresh 报告这份画像是否还在缓存期内。
func (e ExitInfo) fresh(now time.Time) bool {
	return !e.At.IsZero() && now.Sub(e.At) < intelTTL
}

// datacenterHints 仅匹配明确表示云商、托管或机房的 ISP/Org 关键词；
// 无法确定时一律留空，绝不反推为住宅。
var datacenterHints = []string{
	"hosting",
	"datacenter",
	"data center",
	"cloud",
	"vps",
	"colocation",
	"amazon",
	"aws",
	"digitalocean",
	"hetzner",
	"vultr",
	"linode",
	"ovh",
	"cloudflare",
	"alibaba",
	"aliyun",
	"choopa",
	"leaseweb",
	"contabo",
	"scaleway",
	"rackspace",
	"equinix",
}

func inferExitKind(isp, org string) string {
	combined := strings.ToLower(strings.TrimSpace(isp + " " + org))
	if combined == "" {
		return ""
	}
	for _, hint := range datacenterHints {
		if strings.Contains(combined, hint) {
			return "datacenter"
		}
	}
	return ""
}

func parseASN(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	if n, err := strconv.Atoi(trimmed); err == nil {
		if n > 0 {
			return "AS" + strconv.Itoa(n)
		}
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if n, err := strconv.Atoi(s); err == nil {
		if n > 0 {
			return "AS" + strconv.Itoa(n)
		}
		return ""
	}
	if strings.HasPrefix(strings.ToUpper(s), "AS") {
		rest := strings.TrimSpace(s[2:])
		if rest == "" {
			return ""
		}
		if n, err := strconv.Atoi(rest); err == nil {
			if n > 0 {
				return "AS" + strconv.Itoa(n)
			}
			return ""
		}
		return "AS" + rest
	}
	return s
}

// classifyExit 把一次 ipwho.is 出口情报回包转成出口画像。
//
// 任何不可用的形态（success 不为 true、非合法 JSON）都回空值；
// ipwho.is 无法明确识别为机房时 Kind 留空，不按「大概率是住宅」之类猜。
func classifyExit(raw []byte, now time.Time) ExitInfo {
	var p struct {
		Success     bool   `json:"success"`
		IP          string `json:"ip"`
		Country     string `json:"country"`
		CountryCode string `json:"country_code"`
		Region      string `json:"region"`
		City        string `json:"city"`
		Connection  struct {
			ASN json.RawMessage `json:"asn"`
			Org string          `json:"org"`
			ISP string          `json:"isp"`
		} `json:"connection"`
	}
	if json.Unmarshal(raw, &p) != nil || !p.Success {
		return ExitInfo{}
	}

	cc := strings.ToUpper(strings.TrimSpace(p.CountryCode))
	isp := strings.TrimSpace(p.Connection.ISP)
	org := strings.TrimSpace(p.Connection.Org)
	if isp == "" {
		isp = org
	}
	asn := parseASN(p.Connection.ASN)
	if asn != "" && org != "" && !strings.Contains(asn, " ") {
		asn += " " + org
	}

	country := strings.TrimSpace(p.Country)
	if label, ok := regionCountryLabel(cc); ok {
		country = label
	}
	return ExitInfo{
		IP:          strings.TrimSpace(p.IP),
		Country:     country,
		CountryCode: cc,
		Region:      strings.TrimSpace(p.Region),
		City:        strings.TrimSpace(p.City),
		Kind:        inferExitKind(isp, org),
		ISP:         isp,
		ASN:         asn,
		At:          now,
	}
}

// fetchExitInfo 经被描述的那个节点自己的 transport 查一次出口画像。
//
// 查询失败也写 At（空字段 + 时间戳）：否则每次健康探测都会重查一次，网络不通的部署
// 上就是每个号每个周期一次 DNS 超时。代价是一次抖动会让画像空 6 小时——画像空只影响
// 观测，不影响选号。
func fetchExitInfo(ctx context.Context, tr http.RoundTripper) ExitInfo {
	now := time.Now()
	c, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(c, http.MethodGet, intelURL, nil)
	if err != nil {
		return ExitInfo{At: now}
	}
	client := &http.Client{Transport: tr}
	resp, err := client.Do(req)
	if err != nil {
		return ExitInfo{At: now}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ExitInfo{At: now}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	if err != nil {
		return ExitInfo{At: now}
	}
	info := classifyExit(body, now)
	if info.At.IsZero() {
		info.At = now // 回包说 success != true：同样是「查过了，不知道」
	}
	return info
}

// SetExitLookup 打开/关闭「健康探测时顺手查出口画像」（features.proxy_exit_lookup，热生效）。
//
// 服务器配置缺省开启；单元测试里的代理节点不会因此打到外网（测试不打开该开关）。
func (m *Manager) SetExitLookup(on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.exitLookupOn = on
}

// exitDueLocked 该节点是否该查画像：开关打开且画像过期。调用方持 m.mu。
func (m *Manager) exitDueLocked(id string, now time.Time) bool {
	return m.exitLookupOn && !m.exit[id].fresh(now)
}

// setExitLocked 写入新画像（调用方持 m.mu）；出口 IP 变化时打一行日志——换出口是
// 排查时的关键时间点（同一号昨天正常、今天被封，往往就是出口换了）。
func (m *Manager) setExitLocked(id string, info ExitInfo) {
	if info.At.IsZero() {
		return // 查不到：保留旧画像，不把「不知道」写成空
	}
	prev := m.exit[id]
	m.exit[id] = info
	if prev.IP != info.IP {
		parts := []string{info.IP}
		if info.Country != "" {
			parts = append(parts, info.Country)
		}
		if info.Kind == "datacenter" {
			parts = append(parts, "机房")
		}
		if info.ISP != "" {
			parts = append(parts, info.ISP)
		}
		log.Printf("[proxypool] 出口变更 proxy=%s %s（同机房的多个出口一起异常时先看这里）",
			id, strings.Join(parts, " · "))
	}
}
