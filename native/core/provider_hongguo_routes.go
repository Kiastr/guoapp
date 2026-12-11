package core

// 红果取流线路注册表 + 线路健康度。
//
// 【背景：为什么抽出注册表】
// 改造前 resolveHongguoMedia 是硬编码的四段串行：
//   drpys 两段式 → App（video_model 单段）→ 网页播放页 → djapi 备用
// 顺序写死在函数体里，新增一条线路要改核心函数，签名也无法按线路插拔。
// 本文件把它拆成两层：
//   - 注册表（hongguoRoutes）：线路声明成表项，新增线路 = 加一行
//   - 健康度（hongguoRoutesHealth）：消费既有取流请求的成败，
//     连续失败到阈值后在冷却期内跳过该线路
//
// 【设计约束：绝不额外发起探测请求】
// 这一条沿用 lib/playback_route_memory.dart 与 app_preload.go 已确立的原则
// （注释原文：「完全不产生请求」「对风控零额外压力」「切线路本身是本地操作」）。
// 红果自 2026-10-15 起对匿名请求施加设备级门禁（实测 HTTP 200 + 空 body），
// 任何额外探测都会加重风控压力，因此健康度**只记录**既有请求的结果，
// 不主动 ping 端点、不做预热探测、不为了「确认恢复」而发试探请求。
//
// 【与「播放线路」是两层，不要混淆】
//   - 本文件的「线路」= 取流方式（用什么办法拿到 media 列表）
//   - app_playback_routes.go 的 routeIndex = 解析后 candidate media 数组的索引
//     （同一集的多个候选地址），由预加载探活 + PlaybackRouteMemory 选择
// 两者是上下游：本文件产出 media 列表 → 那边从中挑一个播放。
// 那边已有自己的记忆与 TTL（15 分钟），本文件不重复实现、也不改动它。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"time"
)

// 线路标识：用于健康度记账与错误聚合。
const (
	hongguoRouteDrpy = "drpys" // drpys 六神签名 + 两段式取址（multi_video_model + fallback）
	hongguoRouteApp  = "app"   // App video_model 单段
	hongguoRouteWeb  = "web"   // 网页播放页解析
	// hongguoRouteDjapi 第三方备用接口。
	// 注：provider_hongguo_drpy_media.go 的注释记载该上游「已断」，
	// 保留在末位仅作兜底，不因它失败而影响其它线路的记账。
	hongguoRouteDjapi = "djapi"
)

// hongguoRoute 一条取流线路。
//
// 【为什么不设「需要登录」字段】曾经有 NeedsSession 标记 app 线路「匿名必然被拒」，
// 但那是 2026-10-15 门禁期的结论：分发循环从没读过它（字段空转），且 2026-11-11
// 改真签名后 app 线路走 hongguoAnonPlayback 匿名设备注册即可取流——实网无登录态
// 验证 variants=2。结论已过期，字段连同配套错误一起删除。
// 若将来某条线路真的要求登录，请同时补上「分发循环里的检查」，不要只声明不读。
type hongguoRoute struct {
	// Name 线路标识，用于健康度记账与错误聚合。
	Name string
	// Signer 该线路期望使用的签名方案名（插槽位，见 hongguoSigner 说明）。
	// 在分发逻辑落地前，本字段仅作登记用途，不改变任何请求行为。
	Signer string
	// Disabled 静态禁用：该线路已被上游证实停用（不是抖动），不该再花一次请求去试。
	//
	// 【与冷却的区别】skip() 是运行时判断（失败 N 次后在冷却期内跳过，会自愈），
	// 本字段是编译期事实（上游接口已下线，冷却期过了也一样不通）。
	// 两者都只是「跳过」，不删除表项——注册表仍保留该行用于错误聚合与后续复查，
	// 上游若复活只需把本字段改回 false，无需恢复被删的代码。
	Disabled bool
	// DisabledReason 禁用原因（写进错误聚合，让用户看到「已知不可用」而非「本次失败」）。
	DisabledReason string
	// Resolve 执行取流。统一签名为 (seriesID, videoID)，
	// 各线路实际用不到的参数在下面适配时忽略。
	Resolve func(ctx context.Context, d *Downloader, seriesID, videoID string) (providerMedia, error)
}

// hongguoRoutes 线路注册表。**顺序即默认优先级**，与改造前的硬编码顺序一致：
// drpys → app → web → djapi。新增线路在此追加一行即可，无需改 resolveHongguoMedia。
//
// 每条线路用闭包适配到统一签名：
//   - drpys 只需要 videoID（清晰度固定 "auto"，由上层再由 Variants 过滤）
//   - app 只需要 videoID
//   - web / djapi 需要 seriesID + videoID
var hongguoRoutes = []hongguoRoute{
	{
		Name:   hongguoRouteDrpy,
		Signer: "drpys-sixhead",
		Resolve: func(ctx context.Context, d *Downloader, seriesID, videoID string) (providerMedia, error) {
			return d.resolveHongguoDrpyMedia(ctx, videoID, "auto")
		},
	},
	{
		Name:   hongguoRouteApp,
		Signer: "app-sixhead",
		Resolve: func(ctx context.Context, d *Downloader, seriesID, videoID string) (providerMedia, error) {
			return d.resolveHongguoAppMedia(ctx, videoID)
		},
	},
	{
		// 【+233 静态禁用】web（网页播放页 hongguoduanju.com/player/...）已结构性失效：
		// 服务端在 _ROUTER_DATA 的下发里加了 protectedPlayback: true，
		// 页面级 video_player_info / videoList 字段整段消失（2026-12-11 实网复核，
		// 同一部剧 +232 时还是 HTTP 404，现在变成 200 + 受保护标记）。
		// 这是服务端开关，不是签名或参数问题——上游 tsukiyo-zero/hongguotv 也在
		// 2026-11-27 放弃网页路径、整体改走 App 目录接口，没有可跟进的上游修法。
		// 因此按 djapi 同样的处置保留表项、不再实际请求：每次失败少发一次必败请求，
		// 日志里也不会再出现一段永远无法解释的「网页取流失败」。
		// 上游若恢复明文播放，把 Disabled 改回 false 即可，无需恢复被删代码。
		Name:           hongguoRouteWeb,
		Signer:         "none",
		Disabled:       true,
		DisabledReason: "网页明文播放已被服务端关闭（protectedPlayback）",
		Resolve: func(ctx context.Context, d *Downloader, seriesID, videoID string) (providerMedia, error) {
			return d.resolveHongguoWebMedia(ctx, seriesID, videoID)
		},
	},
	{
		// 【静态禁用】djapi（djapi.999888456.xyz）自上游停用后一直未恢复：
		// 实网探测为 TLS 握手阶段即失败（域名不可达），不是签名问题、也不会自愈。
		// 保留在末位仅作登记与错误聚合，不再实际发起请求——每次白试都要等一次
		// 握手超时，等于给「其他线路都失败」的场景额外叠加等待。
		Name:           hongguoRouteDjapi,
		Signer:         "none",
		Disabled:       true,
		DisabledReason: "上游已停用（域名不可达）",
		Resolve: func(ctx context.Context, d *Downloader, seriesID, videoID string) (providerMedia, error) {
			return d.resolveHongguoPlaybackAPI(ctx, seriesID, videoID)
		},
	},
}

// hongguoRouteDispatch 计算本轮分发的执行计划：哪些线路真正发起请求。
// 返回值与 routes 等长，true = 执行，false = 跳过（静态禁用或冷却中）。
//
// 【全熔断兜底：为什么必须有】
// 熔断的价值是「别反复撞一堵墙」，但它有个前提——失败是同质的。
// drpys(v5) 不满足这个前提：v5 的 branch 定序匹配与 _rticket 存在偶发不中，
// 同一台设备同一张剧连点几次的实测结果是有时成功、有时空 body。这类抖动
// 连输三次就触发 30 分钟熔断，而熔断状态跨进程持久化，重启也解不开——
// 用户看到的是「刚才还能播，现在怎么点都报冷却」。
//
// 因此这里加一层兜底：本轮**一条线路都执行不了**时（即所有可用线路都在
// 冷却），强制放行注册表里第一条可用线路一次。
//
// 【判定为什么是「本轮无线路可执行」而不是「所有线路都熔断」】
// 后者会把「从未失败过的备选线路」当成健康项，导致 drpys 已经熔断、
// 但 app/web 还没有失败记录时不肯放行——用户得先白点三次（让 app/web
// 各自累计到阈值），第四次才轮到 drpys。而「一条都执行不了」直接对应
// 用户真正感受到的死锁：这次点击注定什么都试不了，那就不如试首选。
// 只要还有备选线路能试，就先让备选试，不放行冷却中的首选。
//
// 【三个必须守住的边界】
//  1. 放行**不清状态、不延冷却**：成功由 noteOK 正常恢复，失败由 noteFail
//     照常记账。兜底只改变「这次要不要发请求」，不改变健康度状态机。
//  2. 只放行**一条**（首选）：其余冷却线路继续跳过。否则一次点击会连发
//     三四个必然失败的请求，既慢又给风控加压。
//  3. 触发源只有用户主动取流（点播放 / 点重试 / 切集 / 切线路 / 源检测），
//     没有任何定时器或后台预取调用分发——所以这不会退化成「主动探测」，
//     与 provider_hongguo_health.go 顶部「绝不额外发起探测请求」的原则不冲突。
//
// 【最坏代价】原本「立刻回一句冷却中」，变成「真发一次请求、等它超时再报错」。
// 上界是明确的：drpys 单段 12s、匿名注册 10s，Dart 层 resolve 另有 70s 硬超时。
func hongguoRouteDispatch(routes []hongguoRoute, now time.Time) []bool {
	plan := make([]bool, len(routes))
	executable := 0
	for index, route := range routes {
		if route.Disabled {
			continue
		}
		// skip 的副作用只有「半开放行时标记 Probing」，冷却中（tripped）时不动状态
		if hongguoRoutesHealth.skip(route.Name, now) {
			continue
		}
		plan[index] = true
		executable++
	}
	if executable > 0 {
		return plan
	}
	// 本轮没有任何线路可执行 = 死锁：强制放行第一条未静态禁用的线路
	for index, route := range routes {
		if route.Disabled {
			continue
		}
		plan[index] = true
		break
	}
	return plan
}

// hongguoSigner 签名方案的接口（插槽位）。
//
// 【当前状态】签名栈仍由 provider_hongguo_sign.go 的 const 开关直接驱动
// （hongguoUseRealGorgon / hongguoUseRealHelios / hongguoUseRealMedusa
// → xgorgonWith / HeliosFor / BuildMedusaFor），本接口暂不参与请求分发。
//
// 【如何启用】为「把签名也做成可注册项」预留的落地步骤：
//  1. 实现本接口（例如 drpys 那套、App 那套、未来新增的第 N 套签名）
//  2. 在包 init 或首次使用时调用 registerHongguoSigner 注册
//  3. 把 Name() 的返回值填进 route.Signer，再按 route.Signer 取用即可按线路分发
//
// 在分发逻辑落地前，注册器只是空转的目录，对任何现有请求零影响。
type hongguoSigner interface {
	// Name 签名方案名，对应 hongguoRoute.Signer。
	Name() string
	// Sign 就地写入签名结果（请求头 / 查询串）。
	Sign(headers map[string]string, query url.Values) error
}

var (
	hongguoSignerMu sync.RWMutex
	hongguoSigners  = map[string]hongguoSigner{}
)

// registerHongguoSigner 登记一套签名方案。同名覆盖，便于测试替换。
func registerHongguoSigner(signer hongguoSigner) {
	if signer == nil {
		return
	}
	hongguoSignerMu.Lock()
	defer hongguoSignerMu.Unlock()
	hongguoSigners[signer.Name()] = signer
}

// hongguoSignerNamed 取指定名称的签名方案。
func hongguoSignerNamed(name string) (hongguoSigner, bool) {
	hongguoSignerMu.RLock()
	defer hongguoSignerMu.RUnlock()
	signer, ok := hongguoSigners[name]
	return signer, ok
}

// 端点池：每条取流线路的候选 API 端点。
//
// 【为什么默认各只有一个】红果存在多个 API 域，但我们**并未实测确认**
// 其它域接受同一套签名与路径。盲开等于把「已验证可用的单域」换成
// 「可能不通的多域」，风险大于收益。因此默认列表保持现网唯一实测可用的
// 端点（行为与改造前 100% 一致），其余域待实测通过后再追加。
//
// 【扩展方式】验证某个域可用后，直接往对应列表追加一项即可，无需改调用逻辑：
//   - drpys：完整端点（含 path），因为签名以 fullURL 为输入
//   - app：base（不含 path），请求时再拼 path
//
// 追加后自动获得「按序尝试 + 失败记账 + 冷却跳过」的全部行为。
var (
	// hongguoDrpyHosts drpys 第一段（multi_video_model）的候选端点（完整 URL，含 path）。
	hongguoDrpyHosts = []string{hgDrpyVideoAPI}
	// hongguoAppHosts App video_model 的额外候选端点（暂未启用：
	// App 请求尚未做 host 参数化，待具备后再开启；当前为空即行为与改造前一致）。
	hongguoAppHosts []string
)

// hongguoHostKey 端点级记账的键：线路@端点。
//
// 【为什么是复合键】端点健康度必须按「线路 × 端点」分别记账：
// 同一端点在不同线路上的可用性相互独立（例如某域接受 multi_video_model
// 但拒绝 video_model），用复合键可直接复用线路级那套 noteOK / noteFail /
// skip，不必再写一套并行的健康度实现。
func hongguoHostKey(route, host string) string {
	return route + "@" + host
}

// 线路未真正执行时的占位错误：用于错误聚合时给出可读说明，
// 避免 publicError(nil) 输出 <nil> 而让日志失去意义。
var (
	// errHongguoRouteSkipped 该线路近期连续失败，命中冷却期被跳过。
	errHongguoRouteSkipped = errors.New("该线路近期连续失败，冷却期内暂不重试")
	// errHongguoRouteEmptyMedia 线路返回成功但没给播放地址。
	// 改造前这种情况会被当成成功返回，导致上层拿着空 media 去下载；
	// 这里一律按失败处理，继续回退到下一条线路。
	errHongguoRouteEmptyMedia = errors.New("红果取流未返回播放地址")
	// errHongguoRouteDisabled 该线路已被静态禁用（上游证实停用）。
	// 与 skip（运行时冷却）区分：这是确定事实，不参与健康度记账。
	errHongguoRouteDisabled = errors.New("该线路已禁用")
)

// routeErrorOrSkip 把「未执行」的占位错误补成可读文案。
func routeErrorOrSkip(err error) error {
	if err == nil {
		return errors.New("未尝试该线路")
	}
	return err
}

// hongguoAggregateRouteError 把各线路的结局聚合成一条可读错误。
//
// 【为什么首段要单独列出 drpys】改造前这段文案只有 App / 网页 / 备用三段，
// 因为当时首选被当成「必然先试」。但 drpys 一旦被熔断跳过，日志里就只剩
// 「App 取流失败」——用户会误以为是 App 线路的问题，真正首选的失败原因
// （v5 签名抖动 / 空 body / 网络）完全看不见，排查方向直接跑偏。
// 因此补一段主线路，让「谁真失败了、谁只是被跳过」在一条日志里看清。
//
// 【为什么首段用 %v 而不是 %w】多条线路的错误无法用单条 wrap 链表达；
// %w 只留给末位兜底（djapi），保持「最末位可被 errors.Is 追到」的既有行为。
func hongguoAggregateRouteError(errs map[string]error) error {
	return fmt.Errorf("红果主线路取流失败：%v；红果 App 取流失败：%v；网页取流失败：%v；备用取流失败：%w",
		publicError(routeErrorOrSkip(errs[hongguoRouteDrpy])),
		publicError(routeErrorOrSkip(errs[hongguoRouteApp])),
		publicError(routeErrorOrSkip(errs[hongguoRouteWeb])),
		routeErrorOrSkip(errs[hongguoRouteDjapi]))
}

// hongguoEmptyResponse 判定一次红果响应是否为「空响应」。
//
// 【为什么需要】红果自 2026-10-15 起对匿名请求施加设备级门禁：
// HTTP 200 但 body 为空 / data 为空对象。这类响应在 Go 侧不会产生 error，
// 若不判定就会被当成「接口通了但没数据」，掩盖真正的风控原因，
// 也让上层误以为该线路可用而反复重试。
//
// 【当前接入范围】本函数是工具函数，注册表层用它做结果兜底判定；
// 各线路内部若要精确区分「空响应」与「解析失败」，可在拿到 body 后调用它，
// 把返回值转成更明确的错误（如「红果 App 接口返回空内容（疑似设备级风控）」）。
// 改造未改动四个 resolve 函数内部，因此 body 级判定尚未在各线路内接入——
// 空 body 目前仍会以解析错误的形式冒泡，但注册表层会正确记账并在阈值后跳过。
func hongguoEmptyResponse(body []byte, result map[string]any) bool {
	if len(bytes.TrimSpace(body)) == 0 {
		return true
	}
	if len(result) == 0 {
		return true
	}
	// 只有 data 且 data 为空 → 视为空响应（门禁的典型形态）
	if data, ok := result["data"]; ok {
		switch value := data.(type) {
		case nil:
			return true
		case map[string]any:
			return len(value) == 0
		case []any:
			return len(value) == 0
		case string:
			return len(bytes.TrimSpace([]byte(value))) == 0
		}
	}
	// 空 JSON 对象/数组
	trimmed := bytes.TrimSpace(body)
	if bytes.Equal(trimmed, []byte("{}")) || bytes.Equal(trimmed, []byte("[]")) || bytes.Equal(trimmed, []byte("null")) {
		return true
	}
	return false
}

// hongguoEmptyJSONBody 是 hongguoEmptyResponse 的轻量入口：
// 只有原始 body、没有解析结果时，直接用它判定。
func hongguoEmptyJSONBody(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return true
	}
	var probe any
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		// 非 JSON（例如 HTML 错误页）交给调用方按现有逻辑处理，这里不算空。
		return false
	}
	switch value := probe.(type) {
	case nil:
		return true
	case map[string]any:
		return len(value) == 0
	case []any:
		return len(value) == 0
	case string:
		return len(value) == 0
	}
	return false
}
