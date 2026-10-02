// piboy-linksd —— PIBOY 收藏后端（原型）
//
// 数据存服务器 JSON 文件；任何人可查看，管理操作（增/删/导入/建分类）需密码。
// 密码从环境变量 LINKS_ADMIN_PASSWORD 读取。
//
// 监听地址 LINKS_LISTEN_ADDR（默认 127.0.0.1:8092）
// 数据目录 LINKS_DATA_DIR（默认 ./data）
//
// API（密码通过请求头 X-Admin-Password 传递）：
//   GET    /api/links/                      列表（公开）：{categories, links}
//   POST   /api/links/                      添加 {href, title?, categoryId?}（需密码）
//   POST   /api/links/batch                 批量添加 {items:[{href,title?,categoryId?}]}（需密码）
//   DELETE /api/links/{id}                  删除链接（需密码）
//   POST   /api/links/categories            新增分类 {name, parentId?}（需密码，最多 6 层）
//   DELETE /api/links/categories/{id}       删除分类，子分类与链接上移一级（需密码）
//   POST   /api/links/check                 验证密码（需密码，200=有效）
package main

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxCategoryDepth = 6

type Category struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	ParentID string `json:"parentId"` // 空 = 根级
	Order    int    `json:"order"`
	System   bool   `json:"system"` // 系统固定分类（如“首页展示”），不可删除
}

type Link struct {
	ID         string   `json:"id"`
	Href       string   `json:"href"`
	Title      string   `json:"title"`
	CategoryID string   `json:"categoryId"` // 空 = 未分类
	Order      int      `json:"order"`
	Tags       []string `json:"tags"` // 标签，一个链接可多个
	AddedAt    int64    `json:"addedAt"`
}

type Data struct {
	Categories []Category `json:"categories"`
	Links      []Link     `json:"links"`
}

// ---------- 存储 ----------

type Store struct {
	mu   sync.Mutex
	path string
	data Data
}

func NewStore(path string) (*Store, error) {
	s := &Store{path: path}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) load() error {
	b, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			s.data = Data{Categories: []Category{}, Links: []Link{}}
			return s.save()
		}
		return err
	}
	// 旧格式兼容：升级前的纯 links 数组（无分类）→ 迁移为新结构
	trimmed := bytes.TrimLeft(b, " \t\r\n")
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var links []Link
		if err := json.Unmarshal(b, &links); err != nil {
			return fmt.Errorf("解析 %s 失败: %w", s.path, err)
		}
		if links == nil {
			links = []Link{}
		}
		s.data = Data{Categories: []Category{}, Links: links}
		s.ensureOrderFields()
		return s.save()
	}
	if err := json.Unmarshal(b, &s.data); err != nil {
		return fmt.Errorf("解析 %s 失败: %w", s.path, err)
	}
	if s.data.Categories == nil {
		s.data.Categories = []Category{}
	}
	if s.data.Links == nil {
		s.data.Links = []Link{}
	}
	if s.ensureOrderFields() {
		return s.save()
	}
	return nil
}

// ensureOrderFields 旧数据无 order 字段（全部为 0）时按数组顺序补齐，保持原显示顺序。修改过返回 true。
func (s *Store) ensureOrderFields() bool {
	if len(s.data.Links) == 0 {
		return false
	}
	allZero := true
	for _, l := range s.data.Links {
		if l.Order != 0 {
			allZero = false
			break
		}
	}
	if !allZero {
		return false
	}
	for i := range s.data.Links {
		s.data.Links[i].Order = i
	}
	return true
}

func (s *Store) save() error {
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *Store) hasCategory(id string) bool {
	for _, c := range s.data.Categories {
		if c.ID == id {
			return true
		}
	}
	return false
}

// depth 返回分类层级：根级=0，一级子分类=1，……最多 4。
func (s *Store) depth(id string) int {
	d := 0
	for id != "" {
		found := false
		for _, c := range s.data.Categories {
			if c.ID == id {
				id = c.ParentID
				d++
				found = true
				break
			}
		}
		if !found {
			break // 父分类缺失，按当前深度返回
		}
	}
	return d
}

func (s *Store) List() ([]Category, []Link) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cs := make([]Category, len(s.data.Categories))
	copy(cs, s.data.Categories)
	ls := make([]Link, len(s.data.Links))
	copy(ls, s.data.Links)
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].Order < cs[j].Order })
	sort.SliceStable(ls, func(i, j int) bool { return ls[i].Order < ls[j].Order })
	return cs, ls
}

func (s *Store) AddLink(link Link) (Link, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if link.CategoryID != "" && !s.hasCategory(link.CategoryID) {
		return Link{}, fmt.Errorf("分类不存在")
	}
	for _, l := range s.data.Links {
		if l.Href == link.Href {
			return Link{}, fmt.Errorf("这个链接已经收藏过了")
		}
	}
	link.Order = len(s.data.Links) // 新链接排在同组末尾
	s.data.Links = append([]Link{link}, s.data.Links...)
	if err := s.save(); err != nil {
		return Link{}, err
	}
	return link, nil
}

// AddLinksBatch 批量添加：返回 added/duplicates/invalid 计数和错误明细。不抓标题（用域名兜底），保证导入速度。
func (s *Store) AddLinksBatch(items []struct {
	Href       string `json:"href"`
	Title      string `json:"title"`
	CategoryID string `json:"categoryId"`
}) (added, dup, invalid int, errs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[string]bool{}
	for _, l := range s.data.Links {
		seen[l.Href] = true
	}
	var toAdd []Link
	for _, it := range items {
		href, err := normalizeURL(it.Href)
		if err != nil {
			invalid++
			errs = append(errs, fmt.Sprintf("%s: %s", it.Href, err))
			continue
		}
		if seen[href] {
			dup++
			continue
		}
		seen[href] = true
		if it.CategoryID != "" && !s.hasCategory(it.CategoryID) {
			it.CategoryID = "" // 分类不存在 → 归为未分类
		}
		title := strings.TrimSpace(it.Title)
		if title == "" {
			title = hostOf(href)
		}
		toAdd = append(toAdd, Link{
			ID:         fmt.Sprintf("%d", time.Now().UnixNano()),
			Href:       href,
			Title:      title,
			CategoryID: it.CategoryID,
			Order:      len(s.data.Links) + len(toAdd),
			AddedAt:    time.Now().Unix(),
		})
	}
	s.data.Links = append(toAdd, s.data.Links...)
	if err := s.save(); err != nil {
		return 0, 0, 0, []string{"保存失败: " + err.Error()}
	}
	return len(toAdd), dup, invalid, errs
}

func (s *Store) DeleteLink(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, l := range s.data.Links {
		if l.ID == id {
			s.data.Links = append(s.data.Links[:i], s.data.Links[i+1:]...)
			return s.save()
		}
	}
	return fmt.Errorf("链接不存在")
}

func (s *Store) UpdateLinkTitle(id, title string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	title = strings.TrimSpace(title)
	if title == "" {
		return fmt.Errorf("标题不能为空")
	}
	if len([]rune(title)) > 120 {
		title = string([]rune(title)[:120])
	}
	for i := range s.data.Links {
		if s.data.Links[i].ID == id {
			s.data.Links[i].Title = title
			return s.save()
		}
	}
	return fmt.Errorf("链接不存在")
}

// MoveLink 把链接移到新分类（categoryID 空=未分类），排在新分类组末尾。
func (s *Store) MoveLink(id, categoryID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if categoryID != "" && !s.hasCategory(categoryID) {
		return fmt.Errorf("分类不存在")
	}
	for i := range s.data.Links {
		if s.data.Links[i].ID == id {
			if s.data.Links[i].CategoryID != categoryID {
				maxOrder := -1
				for _, l := range s.data.Links {
					if l.CategoryID == categoryID && l.Order > maxOrder {
						maxOrder = l.Order
					}
				}
				s.data.Links[i].CategoryID = categoryID
				s.data.Links[i].Order = maxOrder + 1
			}
			return s.save()
		}
	}
	return fmt.Errorf("链接不存在")
}

// CloneLink 复制链接（有意允许重复：同分类复制出副本）。categoryID 空=未分类。
func (s *Store) CloneLink(id, categoryID string) (Link, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if categoryID != "" && !s.hasCategory(categoryID) {
		return Link{}, fmt.Errorf("分类不存在")
	}
	var src *Link
	for i := range s.data.Links {
		if s.data.Links[i].ID == id {
			src = &s.data.Links[i]
			break
		}
	}
	if src == nil {
		return Link{}, fmt.Errorf("链接不存在")
	}
	maxOrder := -1
	for _, l := range s.data.Links {
		if l.CategoryID == categoryID && l.Order > maxOrder {
			maxOrder = l.Order
		}
	}
	nl := Link{
		ID:         fmt.Sprintf("%d", time.Now().UnixNano()),
		Href:       src.Href,
		Title:      src.Title,
		CategoryID: categoryID,
		Order:      maxOrder + 1,
		AddedAt:    time.Now().Unix(),
	}
	s.data.Links = append([]Link{nl}, s.data.Links...)
	saveErr := s.save()
	if saveErr != nil {
		return Link{}, saveErr
	}
	return nl, nil
}

// CloneCategory 复制分类（名称加「（副本）」，parentID 空=复制到同父级）。
func (s *Store) CloneCategory(id, parentID string) (Category, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var src *Category
	for i := range s.data.Categories {
		if s.data.Categories[i].ID == id {
			src = &s.data.Categories[i]
			break
		}
	}
	if src == nil {
		return Category{}, fmt.Errorf("分类不存在")
	}
	if parentID == "" {
		parentID = src.ParentID // 未指定 = 同父级复制
	}
	if parentID != "" && !s.hasCategory(parentID) {
		return Category{}, fmt.Errorf("父分类不存在")
	}
	if s.depth(parentID) >= maxCategoryDepth {
		return Category{}, fmt.Errorf("分类最多 %d 层", maxCategoryDepth)
	}
	name := src.Name
	runes := []rune(name)
	if len(runes) > 16 {
		name = string(runes[:16])
	}
	name += "（副本）"
	maxOrder := -1
	for _, c := range s.data.Categories {
		if c.ParentID == parentID && c.Order > maxOrder {
			maxOrder = c.Order
		}
	}
	nc := Category{
		ID:       fmt.Sprintf("%d", time.Now().UnixNano()),
		Name:     name,
		ParentID: parentID,
		Order:    maxOrder + 1,
	}
	s.data.Categories = append(s.data.Categories, nc)
	saveErr := s.save()
	if saveErr != nil {
		return Category{}, saveErr
	}
	return nc, nil
}

func (s *Store) AddCategory(name, parentID string) (Category, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	name = strings.TrimSpace(name)
	if name == "" {
		return Category{}, fmt.Errorf("分类名不能为空")
	}
	if len([]rune(name)) > 20 {
		return Category{}, fmt.Errorf("分类名最多 20 个字")
	}
	if parentID != "" {
		if !s.hasCategory(parentID) {
			return Category{}, fmt.Errorf("父分类不存在")
		}
		if s.depth(parentID) >= maxCategoryDepth {
			return Category{}, fmt.Errorf("分类最多 %d 层", maxCategoryDepth)
		}
	}
	c := Category{
		ID:       fmt.Sprintf("%d", time.Now().UnixNano()),
		Name:     name,
		ParentID: parentID,
		Order:    len(s.data.Categories),
	}
	s.data.Categories = append(s.data.Categories, c)
	if err := s.save(); err != nil {
		return Category{}, err
	}
	return c, nil
}

// DeleteCategory 删除分类：子分类与链接的归属上移一级。
func (s *Store) DeleteCategory(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var cat *Category
	for i := range s.data.Categories {
		if s.data.Categories[i].ID == id {
			cat = &s.data.Categories[i]
			break
		}
	}
	if cat == nil {
		return fmt.Errorf("分类不存在")
	}
	if cat.System {
		return fmt.Errorf("系统分类不可删除")
	}
	parent := cat.ParentID
	for i := range s.data.Categories {
		if s.data.Categories[i].ParentID == id {
			s.data.Categories[i].ParentID = parent
		}
	}
	for i := range s.data.Links {
		if s.data.Links[i].CategoryID == id {
			s.data.Links[i].CategoryID = parent
		}
	}
	out := s.data.Categories[:0]
	for _, c := range s.data.Categories {
		if c.ID != id {
			out = append(out, c)
		}
	}
	s.data.Categories = out
	return s.save()
}

// hasCategoryNamed 是否存在指定根级分类（用于幂等创建系统分类）
func (s *Store) hasCategoryNamed(name string) bool {
	for _, c := range s.data.Categories {
		if c.Name == name && c.ParentID == "" {
			return true
		}
	}
	return false
}

// AddSystemCategory 创建系统固定分类（排在最前）。
func (s *Store) AddSystemCategory(name string) (Category, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := Category{
		ID:     fmt.Sprintf("%d", time.Now().UnixNano()),
		Name:   name,
		Order:  -100,
		System: true,
	}
	s.data.Categories = append(s.data.Categories, c)
	if err := s.save(); err != nil {
		return Category{}, err
	}
	return c, nil
}

// ReorderLinks 按 ids 顺序重排某分类（categoryId 空=未分类）下的链接；未列出的接到末尾。
func (s *Store) ReorderLinks(categoryId string, ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if categoryId != "" && !s.hasCategory(categoryId) {
		return fmt.Errorf("分类不存在")
	}
	inGroup := map[string]bool{}
	for i := range s.data.Links {
		if s.data.Links[i].CategoryID == categoryId {
			inGroup[s.data.Links[i].ID] = true
		}
	}
	used := map[string]bool{}
	var ordered []*Link
	for _, id := range ids {
		if used[id] || !inGroup[id] {
			continue
		}
		for i := range s.data.Links {
			if s.data.Links[i].ID == id {
				ordered = append(ordered, &s.data.Links[i])
				used[id] = true
				break
			}
		}
	}
	for i := range s.data.Links {
		l := &s.data.Links[i]
		if inGroup[l.ID] && !used[l.ID] {
			ordered = append(ordered, l)
		}
	}
	for i, l := range ordered {
		l.Order = i
	}
	return s.save()
}

// ReorderCategories 按 ids 顺序重排某父级（父级空=根级）下的分类；未列出的接到末尾。
func (s *Store) ReorderCategories(parentId string, ids []string) error {	s.mu.Lock()
	defer s.mu.Unlock()
	if parentId != "" && !s.hasCategory(parentId) {
		return fmt.Errorf("分类不存在")
	}
	inGroup := map[string]bool{}
	for i := range s.data.Categories {
		if s.data.Categories[i].ParentID == parentId {
			inGroup[s.data.Categories[i].ID] = true
		}
	}
	used := map[string]bool{}
	var ordered []*Category
	for _, id := range ids {
		if used[id] || !inGroup[id] {
			continue
		}
		for i := range s.data.Categories {
			if s.data.Categories[i].ID == id {
				ordered = append(ordered, &s.data.Categories[i])
				used[id] = true
				break
			}
		}
	}
	for i := range s.data.Categories {
		c := &s.data.Categories[i]
		if inGroup[c.ID] && !used[c.ID] {
			ordered = append(ordered, c)
		}
	}
	for i, c := range ordered {
		c.Order = i
	}
	return s.save()
}

// MoveCategory 把分类移到新父级下（newParentID 空=移到根级）。校验层级与防成环。
func (s *Store) MoveCategory(id, newParentID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := -1
	for i := range s.data.Categories {
		if s.data.Categories[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("分类不存在")
	}
	if newParentID != "" {
		if !s.hasCategory(newParentID) {
			return fmt.Errorf("父分类不存在")
		}
		// 防成环：新父级不能是自身或其子孙
		cur := newParentID
		for cur != "" {
			if cur == id {
				return fmt.Errorf("不能移动到自身或其子分类下")
			}
			next := ""
			for _, c := range s.data.Categories {
				if c.ID == cur {
					next = c.ParentID
					break
				}
			}
			cur = next
		}
		if s.depth(newParentID) >= maxCategoryDepth {
			return fmt.Errorf("分类最多 %d 层", maxCategoryDepth)
		}
	}
	c := &s.data.Categories[idx]
	c.ParentID = newParentID
	// 排到新父级组末尾
	maxOrder := -1
	for _, x := range s.data.Categories {
		if x.ParentID == newParentID && x.Order > maxOrder {
			maxOrder = x.Order
		}
	}
	c.Order = maxOrder + 1
	return s.save()
}

// ReplaceAll 全量覆盖（本地优先同步用）。写入前做完整性校验：ID 唯一、引用存在、无环、层级≤4。
func (s *Store) ReplaceAll(in Data) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if in.Categories == nil {
		in.Categories = []Category{}
	}
	if in.Links == nil {
		in.Links = []Link{}
	}
	catIDs := make(map[string]bool, len(in.Categories))
	for _, c := range in.Categories {
		n := strings.TrimSpace(c.Name)
		if n == "" {
			return fmt.Errorf("分类名不能为空")
		}
		if c.ID == "" {
			return fmt.Errorf("存在无 ID 的分类")
		}
		if catIDs[c.ID] {
			return fmt.Errorf("分类 ID 重复: %s", c.ID)
		}
		catIDs[c.ID] = true
	}
	for _, c := range in.Categories {
		if c.ParentID != "" && !catIDs[c.ParentID] {
			return fmt.Errorf("分类引用不存在的父级: %s", c.Name)
		}
	}
	// 无环 + 层级 ≤4
	for _, c := range in.Categories {
		seen := map[string]bool{}
		d := 0
		cur := c.ID
		for cur != "" {
			if seen[cur] {
				return fmt.Errorf("分类存在循环引用: %s", c.Name)
			}
			seen[cur] = true
			next := ""
			for _, x := range in.Categories {
				if x.ID == cur {
					next = x.ParentID
					break
				}
			}
			cur = next
			d++
			if d > maxCategoryDepth {
				return fmt.Errorf("分类层级超过 %d 层: %s", maxCategoryDepth, c.Name)
			}
		}
	}
	linkIDs := make(map[string]bool, len(in.Links))
	for i := range in.Links {
		l := &in.Links[i]
		if l.ID == "" {
			return fmt.Errorf("存在无 ID 的链接")
		}
		if linkIDs[l.ID] {
			return fmt.Errorf("链接 ID 重复: %s", l.ID)
		}
		linkIDs[l.ID] = true
		if l.Href == "" {
			return fmt.Errorf("存在无地址的链接")
		}
		if l.CategoryID != "" && !catIDs[l.CategoryID] {
			return fmt.Errorf("链接引用不存在的分类: %s", l.Href)
		}
		seenTags := map[string]bool{}
		out := l.Tags[:0]
		for _, t := range l.Tags {
			t = strings.TrimSpace(t)
			if t == "" || seenTags[t] {
				continue
			}
			seenTags[t] = true
			out = append(out, t)
		}
		l.Tags = out
	}
	s.data = in
	return s.save()
}

// ---------- 工具 ----------

var titleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

// fetchTitle 抓取页面 <title>；失败返回空串（调用方回退为域名）。
func fetchTitle(href string) string {
	client := &http.Client{Timeout: 6 * time.Second}
	resp, err := client.Get(href)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return ""
	}
	m := titleRe.FindSubmatch(body)
	if len(m) < 2 {
		return ""
	}
	title := strings.Join(strings.Fields(strings.TrimSpace(string(m[1]))), " ")
	if len(title) > 120 {
		title = title[:120]
	}
	return title
}

var schemeRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)

func normalizeURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("链接为空")
	}
	if !schemeRe.MatchString(s) {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("链接格式不对")
	}
	return u.String(), nil
}

func hostOf(href string) string {
	u, err := url.Parse(href)
	if err != nil {
		return href
	}
	return strings.TrimPrefix(u.Hostname(), "www.")
}

// ---------- 可达性检查 ----------

// isPrivateHost 判断是否内网/本机地址（服务器无法访问，跳过检查避免误报）
func isPrivateHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "localhost" || host == "::1" {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false // 域名：不做 DNS 解析（避免耗时与误判）
	}
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()
}

// checkURL 检查单个 URL 可达性：HEAD 优先，失败/405/5xx 回退 GET。
// 返回 (可达, 状态码, 错误信息, 是否跳过内网)。
func checkURL(href string) (ok bool, status int, errMsg string, skipped bool) {
	u, err := url.Parse(href)
	if err != nil || u.Host == "" {
		return false, 0, "地址无效", false
	}
	if isPrivateHost(u.Host) {
		return false, 0, "", true
	}
	client := &http.Client{Timeout: 8 * time.Second}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("重定向过多")
		}
		return nil
	}
	// 用浏览器 UA 请求，减少 WAF 对脚本 UA 的拦截误判
	doReq := func(method string) (*http.Response, error) {
		req, err := http.NewRequest(method, href, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36")
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
		return client.Do(req)
	}
	tryGet := func() (bool, int, string, bool) {
		resp, err := doReq(http.MethodGet)
		if err != nil {
			return false, 0, err.Error(), false
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
		return resp.StatusCode < 400, resp.StatusCode, "", false
	}
	resp, err := doReq(http.MethodHead)
	if err != nil {
		return tryGet()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		// HEAD 非成功（含 403/404/5xx）：一律用 GET 复核，避免 WAF 拦 HEAD 误判
		resp.Body.Close()
		return tryGet()
	}
	defer resp.Body.Close()
	return true, resp.StatusCode, "", false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// ---------- 鉴权 ----------

func adminOK(w http.ResponseWriter, r *http.Request) bool {
	want := os.Getenv("LINKS_ADMIN_PASSWORD")
	if want == "" {
		writeErr(w, http.StatusInternalServerError, "服务器未配置管理密码")
		return false
	}
	got := r.Header.Get("X-Admin-Password")
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		writeErr(w, http.StatusUnauthorized, "密码错误")
		return false
	}
	return true
}

// ---------- handlers ----------

// serveFavicon 按内容输出图标（SVG 必须用 image/svg+xml，否则浏览器不渲染）
func serveFavicon(w http.ResponseWriter, r *http.Request, b []byte) {
	ct := http.DetectContentType(b)
	if len(b) > 0 && b[0] == '<' {
		ct = "image/svg+xml"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(b)
}

func main() {
	addr := os.Getenv("LINKS_LISTEN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8092"
	}
	dataDir := os.Getenv("LINKS_DATA_DIR")
	if dataDir == "" {
		dataDir = "data"
	}
	store, err := NewStore(filepath.Join(dataDir, "links.json"))
	if err != nil {
		log.Fatalf("初始化存储失败: %v", err)
	}
	// 系统默认分类：首页展示（排最前，不可删除，首页方块视图数据源）
	if !store.hasCategoryNamed("首页展示") {
		if _, err := store.AddSystemCategory("首页展示"); err != nil {
			log.Fatalf("创建系统分类失败: %v", err)
		}
	}

	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/links/", func(w http.ResponseWriter, r *http.Request) {
		cs, ls := store.List()
		writeJSON(w, http.StatusOK, map[string]any{"categories": cs, "links": ls})
	})

	// 全量同步（本地优先：编辑在本地，同步时整包覆盖服务器）
	mux.HandleFunc("POST /api/links/sync", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
		var data Data
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
			return
		}
		if err := store.ReplaceAll(data); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	// 批量检查链接可达性（并发，内网跳过）
	mux.HandleFunc("POST /api/links/check-reach", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
		var req struct {
			URLs []string `json:"urls"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
			return
		}
		if len(req.URLs) == 0 {
			writeErr(w, http.StatusBadRequest, "urls 为空")
			return
		}
		if len(req.URLs) > 300 {
			writeErr(w, http.StatusBadRequest, "一次最多检查 300 个链接")
			return
		}
		// 去重
		seen := map[string]bool{}
		var urls []string
		for _, u := range req.URLs {
			u = strings.TrimSpace(u)
			if u == "" || seen[u] {
				continue
			}
			seen[u] = true
			urls = append(urls, u)
		}
		type result struct {
			URL     string `json:"url"`
			OK      bool   `json:"ok"`
			Status  int    `json:"status"`
			Skipped bool   `json:"skipped"`
			Error   string `json:"error,omitempty"`
		}
		results := make([]result, len(urls))
		var wg sync.WaitGroup
		sem := make(chan struct{}, 8) // 并发 8
		for i, u := range urls {
			wg.Add(1)
			go func(i int, u string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				ok, status, errMsg, skipped := checkURL(u)
				results[i] = result{URL: u, OK: ok, Status: status, Skipped: skipped, Error: errMsg}
			}(i, u)
		}
		wg.Wait()
		writeJSON(w, http.StatusOK, map[string]any{"results": results})
	})

	// favicon 代理（curl 抓取）：优先解析收藏链接对应页面的 link icon（含相对路径），
	// 再回退根 favicon.ico / 根路径 link icon；缓存 7 天；失败 404 由前端墙外服务兜底
	mux.HandleFunc("GET /api/links/favicon", func(w http.ResponseWriter, r *http.Request) {
		domain := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("domain")))
		if domain == "" {
			writeErr(w, http.StatusBadRequest, "缺 domain 参数")
			return
		}
		for _, c := range domain {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-') {
				writeErr(w, http.StatusBadRequest, "非法域名")
				return
			}
		}
		cacheDir := filepath.Join(dataDir, "favicons")
		_ = os.MkdirAll(cacheDir, 0o755)
		cacheFile := filepath.Join(cacheDir, domain)
		if b, err := os.ReadFile(cacheFile); err == nil {
			if st, e2 := os.Stat(cacheFile); e2 == nil && st.ModTime().After(time.Now().Add(-7*24*time.Hour)) {
				serveFavicon(w, r, b)
				return
			}
		}
		client := &http.Client{Timeout: 5 * time.Second}
		getHTML := func(u string) ([]byte, bool) {
			resp, err := client.Get(u)
			if err != nil || resp.StatusCode != http.StatusOK {
				if resp != nil {
					resp.Body.Close()
				}
				return nil, false
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
			if err != nil {
				return nil, false
			}
			return b, true
		}
		fetch := func(u string) ([]byte, bool) {
			resp, err := client.Get(u)
			if err != nil || resp.StatusCode != http.StatusOK {
				if resp != nil {
					resp.Body.Close()
				}
				return nil, false
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
			if err != nil || len(b) == 0 {
				return nil, false
			}
			if bytes.Contains(b, []byte("<html")) || bytes.Contains(b, []byte("<!doctype")) {
				return nil, false
			}
			return b, true
		}
		// 解析页面所有 icon 声明，按分辨率降序返回 href 列表（apple-touch 默认 180）
		pageIcons := func(html []byte) []string {
			type ic struct {
				href string
				size int
			}
			var list []ic
			linkRe := regexp.MustCompile(`(?is)<link\b[^>]*>`)
			attr := func(tag []byte, name string) string {
				m := regexp.MustCompile(`(?is)(?:^|\s)` + name + `\s*=\s*["']([^"']*)["']`).FindSubmatch(tag)
				if len(m) < 2 {
					return ""
				}
				return strings.TrimSpace(string(m[1]))
			}
			for _, tag := range linkRe.FindAll(html, -1) {
				rel := strings.ToLower(attr(tag, "rel"))
				href := attr(tag, "href")
				if href == "" || !strings.Contains(rel, "icon") {
					continue
				}
				size := 0
				sizes := strings.ToLower(attr(tag, "sizes"))
				if m := regexp.MustCompile(`(\d+)x\d+`).FindStringSubmatch(sizes); len(m) >= 2 {
					_, _ = fmt.Sscanf(m[1], "%d", &size)
				}
				if size == 0 && strings.Contains(rel, "apple-touch") {
					size = 180
				}
				list = append(list, ic{href, size})
			}
			sort.SliceStable(list, func(i, j int) bool { return list[i].size > list[j].size })
			var out []string
			seen := map[string]bool{}
			for _, it := range list {
				if !seen[it.href] {
					out = append(out, it.href)
					seen[it.href] = true
				}
			}
			return out
		}
		resolveIcon := func(base, href string) string {
			if href == "" {
				return ""
			}
			if strings.HasPrefix(href, "//") {
				return "https:" + href
			}
			if strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") {
				return href
			}
			bu, err := url.Parse(base)
			if err != nil {
				return ""
			}
			hu, err := url.Parse(href)
			if err != nil {
				return ""
			}
			return bu.ResolveReference(hu).String()
		}
		var data []byte
		got := false
		// 1) 收藏链接对应页面的 link icon（优先，相对路径按该页 URL 解析）
		tryIcons := func(html []byte, base string) bool {
			for _, icon := range pageIcons(html) {
				if u := resolveIcon(base, icon); u != "" {
					if b, ok := fetch(u); ok {
						data, got = b, true
						return true
					}
				}
			}
			return false
		}
		if pageURL := strings.TrimSpace(r.URL.Query().Get("url")); pageURL != "" {
			if html, ok := getHTML(pageURL); ok {
				if tryIcons(html, pageURL) {
					got = true
				}
			}
		}
		// 2) 根 favicon.ico
		if !got {
			if b, ok := fetch("https://" + domain + "/favicon.ico"); ok {
				data, got = b, true
			}
		}
		// 3) 根路径首页的 link icon
		if !got {
			if html, ok := getHTML("https://" + domain + "/"); ok {
				if tryIcons(html, "https://"+domain+"/") {
					got = true
				}
			}
		}
		if !got {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = os.WriteFile(cacheFile, data, 0o644)
		serveFavicon(w, r, data)
	})

	// 验证密码（供前端解锁用）
	mux.HandleFunc("POST /api/links/check", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	mux.HandleFunc("POST /api/links/", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var req struct {
			Href       string `json:"href"`
			Title      string `json:"title"`
			CategoryID string `json:"categoryId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
			return
		}
		href, err := normalizeURL(req.Href)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		title := strings.TrimSpace(req.Title)
		if title == "" {
			title = fetchTitle(href) // 后端抓标题，绕开浏览器 CORS
		}
		if title == "" {
			title = hostOf(href)
		}
		link := Link{
			ID:         fmt.Sprintf("%d", time.Now().UnixNano()),
			Href:       href,
			Title:      title,
			CategoryID: strings.TrimSpace(req.CategoryID),
			AddedAt:    time.Now().Unix(),
		}
		link, err = store.AddLink(link)
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"link": link})
	})

	mux.HandleFunc("POST /api/links/batch", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
		var req struct {
			Items []struct {
				Href       string `json:"href"`
				Title      string `json:"title"`
				CategoryID string `json:"categoryId"`
			} `json:"items"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
			return
		}
		if len(req.Items) == 0 {
			writeErr(w, http.StatusBadRequest, "items 为空")
			return
		}
		added, dup, invalid, errs := store.AddLinksBatch(req.Items)
		writeJSON(w, http.StatusOK, map[string]any{
			"added": added, "duplicates": dup, "invalid": invalid, "errors": errs,
		})
	})

	// 复制链接（Ctrl+拖拽）
	mux.HandleFunc("POST /api/links/clone", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var req struct {
			ID         string `json:"id"`
			CategoryID string `json:"categoryId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
			return
		}
		link, err := store.CloneLink(req.ID, strings.TrimSpace(req.CategoryID))
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"link": link})
	})

	// 复制分类（Ctrl+拖拽）
	mux.HandleFunc("POST /api/links/categories/clone", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var req struct {
			ID       string `json:"id"`
			ParentID string `json:"parentId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
			return
		}
		cat, err := store.CloneCategory(req.ID, req.ParentID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"category": cat})
	})

	mux.HandleFunc("DELETE /api/links/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		if err := store.DeleteLink(r.PathValue("id")); err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	mux.HandleFunc("PATCH /api/links/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var req struct {
			Title      *string `json:"title"`
			CategoryID *string `json:"categoryId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
			return
		}
		id := r.PathValue("id")
		if req.Title != nil {
			title := strings.TrimSpace(*req.Title)
			if title == "" {
				writeErr(w, http.StatusBadRequest, "标题不能为空")
				return
			}
			if err := store.UpdateLinkTitle(id, title); err != nil {
				writeErr(w, http.StatusNotFound, err.Error())
				return
			}
		}
		if req.CategoryID != nil {
			if err := store.MoveLink(id, strings.TrimSpace(*req.CategoryID)); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	mux.HandleFunc("POST /api/links/categories", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var req struct {
			Name     string `json:"name"`
			ParentID string `json:"parentId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
			return
		}
		cat, err := store.AddCategory(req.Name, req.ParentID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"category": cat})
	})

	mux.HandleFunc("DELETE /api/links/categories/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		if err := store.DeleteCategory(r.PathValue("id")); err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	mux.HandleFunc("POST /api/links/reorder", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
		var req struct {
			CategoryID string   `json:"categoryId"`
			IDs        []string `json:"ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
			return
		}
		if err := store.ReorderLinks(req.CategoryID, req.IDs); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	mux.HandleFunc("POST /api/links/categories/reorder", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
		var req struct {
			ParentID string   `json:"parentId"`
			IDs      []string `json:"ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
			return
		}
		if err := store.ReorderCategories(req.ParentID, req.IDs); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	// 移动分类到新父级（拖拽）
	mux.HandleFunc("PATCH /api/links/categories/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var req struct {
			ParentID string `json:"parentId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
			return
		}
		if err := store.MoveCategory(r.PathValue("id"), strings.TrimSpace(req.ParentID)); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	log.Printf("piboy-linksd listening on %s (data: %s)", addr, dataDir)
	log.Fatal(http.ListenAndServe(addr, mux))
}
