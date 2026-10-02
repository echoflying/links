#!/usr/bin/env bash
# piboy-links —— 收藏导航一键部署脚本（需要 root 权限）：
#   sudo bash ~/projects/links/deploy/install.sh
#
# 做四件事（幂等，可重复执行）：
#   1. 安装并启动 piboy-linksd.service（127.0.0.1:8092，数据在 ~/projects/links/data/）
#   2. nginx 插入 location ^~ /api/links/ → 8092（自动备份，已存在则跳过）
#   3. nginx 插入 location ^~ /links/ → /var/www/links-site/（收藏导航前端）
#   4. 前端 index.html 部署到 /var/www/links-site/
#   5. nginx -t + reload，全链路验证
set -euo pipefail

SRC=/home/piboy/projects/links
SRV=/etc/systemd/system/piboy-linksd.service
# 注意：实际生效的是 sites-enabled（独立文件，非软链），不要改 sites-available
NGX=/etc/nginx/sites-enabled/piboyxyz
WEB=/var/www/links-site/index.html

[ -f "$SRC/.env" ] || { echo "缺少 $SRC/.env（LINKS_ADMIN_PASSWORD）"; exit 1; }
grep -q '^LINKS_ADMIN_PASSWORD=.' "$SRC/.env" || { echo ".env 里 LINKS_ADMIN_PASSWORD 为空，请先填写"; exit 1; }

echo "===== 1/5 systemd：安装 piboy-linksd.service ====="
install -m 644 "$SRC/deploy/piboy-linksd.service" "$SRV"
systemctl daemon-reload
systemctl enable piboy-linksd 2>/dev/null || true
systemctl restart piboy-linksd   # 无条件重启，确保加载最新二进制
sleep 0.5
systemctl is-active piboy-linksd
curl -sf http://127.0.0.1:8092/api/links/ > /dev/null && echo "  → API ok"

echo "===== 2/5 nginx：插入 /api/links/ 反代 ====="
if grep -q "location ^~ /api/links/" "$NGX"; then
  echo "  → /api/links/ 已存在，跳过插入"
else
  mkdir -p /etc/nginx/backups && cp "$NGX" /etc/nginx/backups/piboyxyz.bak-$(date +%Y%m%d-%H%M%S)
  python3 - "$NGX" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read()
block = '''    # ===== piboy 收藏导航后端（piboy-linksd，独立服务 8092） =====
    location ^~ /api/links/ {
        proxy_pass http://127.0.0.1:8092;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto https;
        proxy_http_version 1.1;
        proxy_read_timeout 60s;
    }

'''
anchor = '    location = / {'
assert anchor in s, '找不到插入锚点: ' + anchor
s = s.replace(anchor, block + anchor, 1)
open(p, 'w').write(s)
PY
  echo "  → 已插入 location，备份见 /etc/nginx/backups/"
fi

echo "===== 3/5 nginx：插入 /links/ 静态目录（收藏导航前端）====="
if grep -q "location ^~ /links/" "$NGX"; then
  echo "  → /links/ 已存在，跳过插入"
else
  mkdir -p /etc/nginx/backups && cp "$NGX" /etc/nginx/backups/piboyxyz.bak-$(date +%Y%m%d-%H%M%S)
  python3 - "$NGX" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read()
block = '''    # ===== 收藏导航前端（/var/www/links-site/）=====
    location = /links { return 308 /links/; }
    location ^~ /links/ {
        alias /var/www/links-site/;
        index index.html;
    }

'''
anchor = '    location = / {'
assert anchor in s, '找不到插入锚点: ' + anchor
s = s.replace(anchor, block + anchor, 1)
open(p, 'w').write(s)
PY
  echo "  → 已插入 /links/ location，备份见 /etc/nginx/backups/"
fi

echo "===== 4/5 前端：部署 index.html ====="
install -d /var/www/links-site
install -m 644 "$SRC/index.html" "$WEB"

echo "===== 5/5 nginx reload + 全链路验证 ====="
nginx -t
systemctl reload nginx
curl -sf https://piboy.xyz/api/links/ > /dev/null && echo "  → 线上 API ok"
curl -sf https://piboy.xyz/links | grep -q 'PIBOY' && echo "  → 收藏导航 /links ok"

echo "===== 完成 ====="
echo "管理密码在 $SRC/.env（LINKS_ADMIN_PASSWORD）"
echo "改密码：编辑 .env 后 sudo systemctl restart piboy-linksd"
