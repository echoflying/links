# piboy-links · 收藏导航

单文件前端的个人收藏导航：分类方块首页 + 管理编辑页 + 标签云 + 全站搜索 + 导入/导出 + 可达性检查。后端为纯标准库 Go 服务，数据本地 JSON 存储，支持手动/定时同步。

## 功能

- **访问门槛**：密码保护（未登录显示登录页，凭密码进入收藏）
- **方块导航首页**：分类方块网格、点击最多、最近访问、TAG 云筛选、全站搜索（URL/标题/TAG/分类）
- **管理编辑页**（`#/edit`）：树形分类管理、链接增删改、标签管理、拖拽排序、点击排行、最近删除恢复、浏览器收藏夹导入（HTML/JSON 对比向导）、链接可达性检查
- **本地优先**：编辑全部落在浏览器 localStorage，手动/每分钟自动同步到服务器；点击记录仅存本机

## 技术栈

- 前端：单文件 `index.html`（原生 JS + Leaflet-free，零依赖）
- 后端：Go 标准库（`server/main.go`），无任何第三方依赖

## 快速开始

```bash
# 1. 配置
cp .env.example .env        # 填写 LINKS_ADMIN_PASSWORD

# 2. 构建后端
cd server && go build -o ../dist/piboy-linksd . && cd ..

# 3. 运行（开发）
LINKS_LISTEN_ADDR=127.0.0.1:8092 LINKS_DATA_DIR=./data \
  LINKS_ADMIN_PASSWORD=$(grep -oP '(?<=LINKS_ADMIN_PASSWORD=).*' .env) \
  ./dist/piboy-linksd

# 4. 浏览器访问
open http://127.0.0.1:8092/   # 前端需 nginx 托管；开发可用任意静态服务器
```

## 部署（systemd + nginx）

```bash
# 一键部署（幂等）：安装服务 + nginx 路由 + 前端文件 + 验证
sudo bash deploy/install.sh
```

部署脚本做四件事：

1. **systemd**：安装 `piboy-linksd.service`（127.0.0.1:8092，`LINKS_DATA_DIR=~/projects/links/data`）
2. **nginx**：`/api/links/` 反代 → 8092；`/links/` → 前端静态目录
3. **前端**：`index.html` 部署到 web 根
4. **验证**：`nginx -t` + reload + 线上 API/页面自检

改密码：编辑 `.env` 后 `sudo systemctl restart piboy-linksd`。

## 配置项

| 环境变量 | 默认 | 说明 |
|---|---|---|
| `LINKS_ADMIN_PASSWORD` | （必填） | 管理密码，前端登录门槛校验 |
| `LINKS_LISTEN_ADDR` | `127.0.0.1:8092` | 监听地址 |
| `LINKS_DATA_DIR` | `./data` | 数据目录（`links.json` + `favicons/`） |

## 数据格式

`data/links.json`：

```json
{
  "categories": [{ "id": "...", "name": "首页展示", "parentId": "", "order": 0, "system": true }],
  "links": [{ "id": "...", "href": "https://...", "title": "...", "categoryId": "...", "order": 0, "tags": ["标签"] }]
}
```

- `system: true` 的分类为「首页展示」系统分类（公开首页展示其下子树）
- 标签 `tags` 多值；初始时自动按分类路径拆分
- 点击记录/最近访问仅存浏览器 localStorage，不上服务器

## API

| 接口 | 说明 |
|---|---|
| `GET /api/links/` | 拉取全量数据（无需密码，供公开读取） |
| `POST /api/links/check` | 密码校验（`X-Admin-Password` 头） |
| `POST /api/links/check-reach` | 可达性检查（需密码） |
| `POST /api/links/` | 全量保存（需密码） |

## 开源许可

[MIT](LICENSE)

## 致谢

- 前端图标：[Tabler Icons](https://tabler.io/icons)（内联 SVG）

## 部署

- 前端：`cp index.html /var/www/links-site/`
- 后端：`go build -o dist/piboy-linksd ./server && sudo systemctl restart piboy-linksd`
- 服务：systemd `piboy-linksd`，监听 `127.0.0.1:8092`，nginx `/api/links/` 反代
