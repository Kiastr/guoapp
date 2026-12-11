package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"duanjuapp/native/core/hgv5"
)

const hongguoBaseURL = "https://hongguoduanju.com"

// errHongguoDetailMissing 官网明确回了「没有这部剧」。
//
// 和网络故障要分开处理：App 内容接口（video_detail）对匿名设备一律返回空
// body（实测三个注册身份全空），所以详情链路必然落到官网兜底；此时
// 「App 详情失败」这条噪声对用户毫无信息量，真正的原因只有官网这一句。
var errHongguoDetailMissing = errors.New("红果官网没有这部剧（可能已下架，或只在 App 端存在）")

// hongguoIsNotFound 判断一次官网抓取是不是「资源不存在」（HTTP 404）。
//
// 为什么用文本判断而不是判类型：状态码是 fetchProviderText 内部用
// catalogResponseError 拼进错误串的（"<host> HTTP <code>"），要拿到结构化
// 状态码得改全局错误类型，会波及所有内置源的错误文案与重试判断。这里只看
// 结尾，改动面最小，也够用。
func hongguoIsNotFound(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	const marker = " HTTP 404"
	idx := strings.Index(text, marker)
	if idx < 0 {
		return false
	}
	// 状态码后面只可能是结尾，或 catalogResponseError 带 reason 时的冒号
	// （"<host> HTTP 404：<原因>"）。用前缀判断而不是 HasSuffix，是为了兼容
	// 带原因形态；再往后看一位，避免把 "HTTP 4040" 这类误判成 404。
	rest := text[idx+len(marker):]
	return rest == "" || strings.HasPrefix(rest, "：") || strings.HasPrefix(rest, ":")
}

func (d *Downloader) fetchHongguoDramas(ctx context.Context) ([]Drama, error) {
	initialized := hongguoCatalogInitialized(d.hongguoCatalogSnapshot())
	dramas, appErr := d.fetchHongguoAppCatalog(ctx)
	if len(dramas) > 0 || appErr == nil && initialized {
		return dramas, appErr
	}
	if ctx.Err() != nil {
		return dramas, ctx.Err()
	}
	webDramas, webErr := d.fetchHongguoWebDramas(ctx)
	if len(webDramas) > 0 && webErr == nil {
		return webDramas, nil
	}
	return webDramas, errors.Join(appErr, webErr)
}

func (d *Downloader) fetchHongguoWebDramas(ctx context.Context) ([]Drama, error) {
	routes := []struct {
		path string
		name string
	}{
		{path: "real-drama", name: "真人剧"},
		{path: "comic-drama", name: "漫剧"},
		{path: "ai-drama", name: "AI剧"},
		{path: "comic", name: "动漫"},
	}
	type routeResult struct {
		dramas []Drama
		err    error
	}
	results := make(chan routeResult, len(routes))
	for _, route := range routes {
		route := route
		go func() {
			dramas, err := d.fetchHongguoRoute(ctx, route.path, route.name)
			results <- routeResult{dramas: dramas, err: err}
		}()
	}
	seen := map[string]bool{}
	var out []Drama
	var failures []error
	for range routes {
		result := <-results
		if result.err != nil {
			failures = append(failures, result.err)
		}
		for _, drama := range result.dramas {
			if drama.ID != "" && !seen[drama.ID] {
				seen[drama.ID] = true
				out = append(out, drama)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].DisplayTitle() < out[j].DisplayTitle() })
	return out, errors.Join(failures...)
}

func (d *Downloader) fetchHongguoRoute(ctx context.Context, route, category string) ([]Drama, error) {
	pages := d.cfg.MaxPagesPerSort
	if pages < 1 {
		pages = 1
	}
	var dramas []Drama
	seen := map[string]bool{}
	for page := 1; page <= pages; page++ {
		items, totalPages, err := d.fetchHongguoCategoryPage(ctx, route+"?page="+strconv.Itoa(page), category)
		if err != nil {
			return dramas, fmt.Errorf("%s: %w", category, err)
		}
		if totalPages > pages {
			pages = totalPages
			if pages > 500 {
				pages = 500
			}
		}
		reportLibraryProgress(ctx, sourceHongguo, items, nil, false)
		added := 0
		for _, drama := range items {
			if !seen[drama.ID] {
				seen[drama.ID] = true
				dramas = append(dramas, drama)
				added++
			}
		}
		if added == 0 || len(items) < 24 {
			break
		}
	}
	return dramas, nil
}

func (d *Downloader) fetchHongguoCategoryPage(ctx context.Context, route, category string) ([]Drama, int, error) {
	body, err := d.fetchProviderText(ctx, hongguoBaseURL+"/category/"+route, hongguoBaseURL+"/")
	if err != nil {
		// 翻到总页数之外时官网直接 404（实测 real-drama totalPages=34，
		// page=35 即 404，三个剧类都一样）。语义上这就是「没有这一页」，
		// 按空页返回，交给调用方「条目不足一页即停」的逻辑自然收尾——
		// 否则裸 HTTP 404 会一路冒到界面，整个剧库变成一条红色报错。
		if hongguoIsNotFound(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	data := parseRouterData(body)
	page := routerLoaderMap(data, "category_page", "category_$")
	if len(page) == 0 || page["isSuccess"] == false {
		return nil, 0, errors.New("红果分类数据不可用，可能是页面结构或访问权限变化")
	}
	items := anyList(page["recommendList"])
	out := make([]Drama, 0, len(items))
	for _, item := range items {
		if dr := hongguoDramaFromAny(item, category); dr.ID != "" {
			out = append(out, dr)
		}
	}
	pages, _ := strconv.Atoi(mapString(nestedMap(page, "pagination"), "totalPages"))
	return out, pages, nil
}

// fetchHongguoWebHomeSections 抓官网首页的四个板块（热播短剧 / 热播真人剧 /
// 热播漫剧 / 热播 AI 剧，各 9 条），供「推荐」在 App 接口空 body 时兜底。
//
// 【为什么推荐也要兜底】推荐页走 App 的 landpage，匿名设备整段空 body；失败时
// 上层只能退回上一次的缓存并挂一条警告，用户看到的就是「刷新没反应 + 源状态
// 一条红字」。官网首页这 36 部是同一时刻真实在架的内容——虽然它同样是固定的
// 热播序列（官网没有「最新」入口，分类页条目也没有任何时间字段），但至少是
// 有效内容、界面不再报错。
func (d *Downloader) fetchHongguoWebHomeSections(ctx context.Context) ([]Drama, error) {
	body, err := d.fetchProviderText(ctx, hongguoBaseURL+"/", hongguoBaseURL+"/")
	if err != nil {
		return nil, err
	}
	data := parseRouterData(body)
	page := routerLoaderMap(data, "page")
	if len(page) == 0 {
		return nil, errors.New("红果首页数据不可用，可能是页面结构或访问权限变化")
	}
	seen := map[string]bool{}
	var out []Drama
	for _, section := range anyList(page["homeSections"]) {
		entry, _ := section.(map[string]any)
		for _, value := range anyList(entry["video_list"]) {
			drama := hongguoDramaFromAny(value, "推荐")
			if drama.ID == "" || seen[drama.ID] {
				continue
			}
			seen[drama.ID] = true
			out = append(out, drama)
		}
	}
	return out, nil
}

func (d *Downloader) fetchHongguoChapters(ctx context.Context, sourceID string) (string, []Chapter, error) {
	sourceID = strings.TrimPrefix(strings.TrimSpace(sourceID), "hg-series-v1:")
	if sourceID == "" {
		return "", nil, fmt.Errorf("empty hongguo sourceID")
	}
	entry, appErr := d.hongguoAppDetail(ctx, sourceID)
	if appErr == nil {
		return entry.Drama.DisplayTitle(), append([]Chapter(nil), entry.Chapters...), nil
	}
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}
	title, chapters, webErr := d.fetchHongguoWebChapters(ctx, sourceID)
	if webErr == nil {
		return title, chapters, nil
	}
	// 官网明确「没有这部剧」时只报这一句。App 详情接口对匿名设备一律
	// 空 body（实测），把「App 详情失败」拼在前面只会把真正的原因埋掉。
	if errors.Is(webErr, errHongguoDetailMissing) {
		return "", nil, webErr
	}
	return "", nil, fmt.Errorf("App 详情失败: %v；网页详情失败: %w", publicError(appErr), webErr)
}

func (d *Downloader) fetchHongguoWebChapters(ctx context.Context, sourceID string) (string, []Chapter, error) {
	body, err := d.fetchProviderText(ctx, hongguoBaseURL+"/detail?series_id="+url.QueryEscape(sourceID), hongguoBaseURL+"/")
	if err != nil {
		// 官网对不存在的 series_id 回 HTTP 404（实测随机 ID → 404，
		// 真实 ID → 200 且带 vid_list）。收藏里来自 App 空间、或已下架的剧
		// 都会走到这里，原先界面直接显示 "hongguoduanju.com HTTP 404"。
		if hongguoIsNotFound(err) {
			return "", nil, errHongguoDetailMissing
		}
		return "", nil, err
	}
	data := parseRouterData(body)
	page := routerLoaderMap(data, "detail_page", "detail_")
	detail, _ := page["seriesDetail"].(map[string]any)
	if len(detail) == 0 {
		return "", nil, fmt.Errorf("hongguo detail is empty")
	}
	title := firstNonEmpty(mapString(detail, "series_name", "series_title", "name"), sourceID)
	vids := anyList(detail["vid_list"])

	// 【+232：详情页分集退化兜底，对齐 tsukiyo-zero/hongguotv 2026-11-27 修复】
	// 官网 detail 的 vid_list 自 11-27 起只给前 3 集（渐进加载），且 vid 从纯数字
	// 变成 `v1_xxx` 前缀——播放接口不认，下游 resolveHongguoMedia 的 hongguoNumericID
	// 纯数字校验会把正常分集判成「ID 无效」，导致取流全失败（实测两部剧都只解析出 3 集）。
	// 退化判据：vid_list 为空、出现 `v1_` 前缀（非纯数字）、或数量明显少于 episode_cnt。
	// 命中时改走 App 目录接口 all_items 取完整数字分集（复用 V5 签名栈，实测 110 集），
	// 成功则直接用；失败才回退原网页 vid_list（并过滤掉 v1_ 等无效 ID），行为不比升级前差。
	if hongguoVidsDegraded(vids, detail) {
		if ids, aerr := hgv5.FetchAllItems(ctx, sourceID); aerr == nil && len(ids) > 0 {
			chapters := make([]Chapter, 0, len(ids))
			for idx, vid := range ids {
				chapters = append(chapters, Chapter{ID: providerChapterID(sourceHongguo, sourceID, vid), Source: sourceHongguo, Title: fmt.Sprintf("第%d集", idx+1), VideoURL: "hongguo-cenc://" + vid, CurrentEpisode: rawEpisode(idx + 1)})
			}
			return title, chapters, nil
		}
	}
	chapters := make([]Chapter, 0, len(vids))
	for i, v := range vids {
		vid := strings.TrimSpace(fmt.Sprint(v))
		// 11-27 起网页可能混入 v1_ 前缀的无效 ID，跳过以免带进取流链路。
		if vid == "" || vid == "<nil>" || !hongguoNumericID.MatchString(vid) {
			continue
		}
		idx := i + 1
		chapters = append(chapters, Chapter{ID: providerChapterID(sourceHongguo, sourceID, vid), Source: sourceHongguo, Title: fmt.Sprintf("第%d集", idx), VideoURL: "hongguo-cenc://" + vid, CurrentEpisode: rawEpisode(idx)})
	}
	if len(chapters) == 0 {
		return title, nil, errors.New("红果详情没有返回剧集 ID")
	}
	return title, chapters, nil
}

// hongguoVidsDegraded 判断官网详情页的 vid_list 是否已退化（2026-11-27 变更）：
//   - 任一 vid 非纯数字（如 v1_xxx 前缀）→ 退化，播放接口不认；
//   - vid_list 数量少于标称总集数（episode_cnt / total_episode）→ 退化，官网只给前 3 集。
//
// 抽成纯函数便于单测覆盖，不依赖网络。
func hongguoVidsDegraded(vids []any, detail map[string]any) bool {
	for _, v := range vids {
		if vid := strings.TrimSpace(fmt.Sprint(v)); vid != "" && !hongguoNumericID.MatchString(vid) {
			return true
		}
	}
	total, _ := strconv.Atoi(mapString(detail, "episode_cnt", "total_episode"))
	return total > len(vids) && len(vids) > 0
}

func parseRouterData(raw string) map[string]any {
	idx := regexp.MustCompile(`(?s)(?:window\.)?_ROUTER_DATA\s*=\s*`).FindStringIndex(raw)
	if idx == nil {
		return nil
	}
	var data map[string]any
	dec := json.NewDecoder(strings.NewReader(raw[idx[1]:]))
	dec.UseNumber()
	if err := dec.Decode(&data); err != nil {
		return nil
	}
	return data
}

func (d *Downloader) resolveHongguoMedia(ctx context.Context, task Task) (providerMedia, error) {
	source, seriesID, ok := splitProviderDramaID(task.DramaID)
	if !ok || source != sourceHongguo {
		return providerMedia{}, fmt.Errorf("红果章节缺少剧 ID，请刷新剧库后重新加入队列")
	}
	videoID := strings.TrimPrefix(task.Chapter.VideoURL, "hongguo-cenc://")
	if !hongguoNumericID.MatchString(videoID) || !hongguoNumericID.MatchString(seriesID) {
		return providerMedia{}, fmt.Errorf("红果章节 ID 无效，请重新获取章节")
	}
	// 健康度跨进程保留：首次进入时加载，退出前回写（仅在状态变化时才真正落盘）。
	// 否则每次冷启动都会从第一条线路重新白试一轮。
	hongguoRoutesHealth.loadFrom(d.cfg.dataDir)
	defer hongguoRoutesHealth.saveTo(d.cfg.dataDir)

	// 按注册表顺序逐条尝试（详见 provider_hongguo_routes.go）：
	// drpys 两段式 → App video_model 单段 → 网页 → djapi 备用，顺序与改造前一致。
	//
	// 每条线路的成功/失败都会记账（noteOK / noteFail），连续失败达阈值后
	// 冷却期内直接跳过——不再每次都先白试一次。记账只消费既有请求的结果，
	// 不额外发起探测请求。
	errs := make(map[string]error, len(hongguoRoutes))
	// 执行计划：哪些线路本轮真正发请求（静态禁用 / 冷却中 = 跳过）。
	// 冷却状态的判定与「全熔断兜底」都收在 hongguoRouteDispatch 里，
	// 本函数只负责按计划执行、记账、聚合错误（见 provider_hongguo_routes.go）。
	dispatch := hongguoRouteDispatch(hongguoRoutes, time.Now())
	for index, route := range hongguoRoutes {
		// 静态禁用：上游已证实停用，连冷却探测都不做（见表项注释）。
		// 不记账：确定不通不是「本次失败」，记进去只会污染健康度统计。
		if route.Disabled {
			errs[route.Name] = fmt.Errorf("%w：%s", errHongguoRouteDisabled, route.DisabledReason)
			continue
		}
		// 冷却跳过。注意：全熔断时首选线路在 dispatch 里已被强制放行，
		// 这里的 false 一定意味着「它还在冷却且不是本次放行的那一条」。
		if !dispatch[index] {
			errs[route.Name] = errHongguoRouteSkipped
			continue
		}
		media, err := route.Resolve(ctx, d, seriesID, videoID)
		if err == nil && strings.TrimSpace(media.URL) == "" {
			// 线路「返回成功但没有播放地址」一律按失败处理并继续回退
			err = errHongguoRouteEmptyMedia
		}
		if err == nil {
			hongguoRoutesHealth.noteOK(route.Name)
			// 带上来源线路：播放层探活失败时可据此把失败回流给线路健康度
			media.Route = route.Name
			for variant := range media.Variants {
				media.Variants[variant].Route = route.Name
			}
			return media, nil
		}
		hongguoRoutesHealth.noteFail(route.Name, time.Now(), hongguoClassifyFailure(err))
		errs[route.Name] = err
		if ctxErr := ctx.Err(); ctxErr != nil {
			return providerMedia{}, ctxErr
		}
	}
	// 聚合错误：由 hongguoAggregateRouteError 统一生成，
	// 逐段交代主线路 / App / 网页 / 备用的结局（见 provider_hongguo_routes.go）。
	return providerMedia{}, hongguoAggregateRouteError(errs)
}

func (d *Downloader) resolveHongguoWebMedia(ctx context.Context, seriesID, videoID string) (providerMedia, error) {
	pageURL := hongguoBaseURL + "/player/" + url.PathEscape(seriesID) + "/" + url.PathEscape(videoID)
	body, err := d.fetchProviderText(ctx, pageURL, hongguoBaseURL+"/")
	if err != nil {
		return providerMedia{}, err
	}
	page := routerLoaderMap(parseRouterData(body), "player_", "player_page")
	if mapString(page, "vid") != videoID || mapString(page, "series_id") != seriesID {
		return providerMedia{}, fmt.Errorf("红果未返回所请求的剧集，可能仅允许网页试看；请在站点确认该集的访问权限")
	}
	info, _ := page["video_player_info"].(map[string]any)
	addresses := hongguoMediaAddresses(info)
	if len(addresses) == 0 {
		return providerMedia{}, fmt.Errorf("红果该集未提供公开播放地址，可能需要登录或 App 授权；不会将试看集冒充该集下载")
	}
	duration, _ := strconv.ParseFloat(mapString(info, "duration"), 64)
	media := providerMedia{URL: addresses[0], Referer: d.providerBaseURL(sourceHongguo) + "/", Duration: time.Duration(duration * float64(time.Second))}
	for _, address := range addresses {
		variant := media
		variant.URL, variant.Variants = address, nil
		media.Variants = append(media.Variants, variant)
	}
	return media, nil
}

func hongguoDramaFromAny(v any, category string) Drama {
	m, ok := v.(map[string]any)
	if !ok {
		return Drama{}
	}
	vd, _ := m["video_data"].(map[string]any)
	if len(vd) == 0 {
		vd = m
	}
	sourceID := firstNonEmpty(mapString(vd, "series_id_str", "series_id"), mapString(m, "series_id_str", "series_id"), mapString(vd, "keyword"), mapString(m, "keyword"))
	if !hongguoNumericID.MatchString(sourceID) {
		return Drama{}
	}
	title := firstNonEmpty(mapString(vd, "series_title", "series_name", "title"), mapString(m, "series_name", "name"), sourceID)
	cover := firstNonEmpty(mapString(vd, "series_cover", "cover"), mapString(m, "series_cover"))
	intro := firstNonEmpty(mapString(vd, "series_intro", "video_desc"), mapString(m, "series_intro"))
	count := firstNonEmpty(mapString(vd, "episode_cnt"), mapString(m, "episode_cnt"))
	remark := firstNonEmpty(mapString(vd, "episode_right_text"), mapString(m, "episode_right_text"))
	releaseStatus := releaseStatusFromRemark(remark)
	if mapString(vd, "series_status") == "1" {
		releaseStatus = "finished"
	} else if mapString(vd, "series_status") == "0" {
		releaseStatus = "ongoing"
	}
	if remark == "" && count != "" {
		remark = "共" + count + "集"
	}
	tags := mapStringSlice(vd, "tags")
	for _, value := range anyList(vd["category_list"]) {
		item, _ := value.(map[string]any)
		if name := mapString(item, "name"); name != "" && !slices.Contains(tags, name) {
			tags = append(tags, name)
		}
	}
	var categories []struct {
		Name string `json:"name"`
	}
	if json.Unmarshal([]byte(mapString(vd, "category_schema")), &categories) == nil {
		for _, item := range categories {
			if item.Name != "" && !slices.Contains(tags, item.Name) {
				tags = append(tags, item.Name)
			}
		}
	}
	genre := mapString(vd, "category_name", "categoryName", "category")
	if genre == "" && len(tags) > 0 {
		genre = tags[0]
	}
	return Drama{ID: providerDramaID(sourceHongguo, sourceID), Source: sourceHongguo, SourceID: sourceID, Title: title, Name: title, Desc: intro, Intro: intro, Cover: cover, CoverURL: cover, CategoryName: firstNonEmpty(genre, category), ChannelName: "红果", Remark: remark, TotalEpisode: count, EpisodeCount: count, Tags: tags, ReleaseStatus: releaseStatus, Score: mapString(vd, "score"), Views: mapString(vd, "series_play_cnt", "play_cnt"), Heat: hongguoHeat(vd), OnlineDate: hongguoOnlineDate(vd, time.Now())}
}

func nestedMap(v any, keys ...string) map[string]any {
	cur, _ := v.(map[string]any)
	for _, key := range keys {
		if cur == nil {
			return nil
		}
		cur, _ = cur[key].(map[string]any)
	}
	return cur
}

func routerLoaderMap(data map[string]any, names ...string) map[string]any {
	loader, _ := data["loaderData"].(map[string]any)
	for _, name := range names {
		if page, _ := loader[name].(map[string]any); len(page) > 0 {
			return page
		}
	}
	for key, value := range loader {
		for _, name := range names {
			if strings.TrimSuffix(name, "$") != "" && strings.HasPrefix(key, strings.TrimSuffix(name, "$")) {
				if page, _ := value.(map[string]any); len(page) > 0 {
					return page
				}
			}
		}
	}
	return nil
}

func anyList(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case map[string]any:
		for _, key := range []string{"list", "items", "data"} {
			if out := anyList(x[key]); len(out) > 0 {
				return out
			}
		}
	}
	return nil
}
