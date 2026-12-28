# 版本发布

不跟上游 `1.x`。发版是打时间标签并推送，工作流看到 `v*` 才创建 Release。

版本号是上海时间，形如 `v2026.12.29.930`：

- `2026.12.29` 是日期，月和日不补零
- `930` 是 9:30，时不补零、分两位、不带秒
- 标签、Release、二进制用同一个号；二进制里不带 `v`，面板会自己加
- 不要打 `v1.x` 标签，也不要手改 `appVersion`

```bash
# 注意：本机（Windows / git-bash）没有 tzdata，`TZ=Asia/Shanghai date` 会**静默回落 UTC**，
# 打出来的标签整整早 8 小时。用显式加 8 小时，兼容有无 tzdata 两种环境：
VERSION=$(TZ=Asia/Shanghai date +%Y.%-m.%-d.%-H%M)
[ "$(TZ=UTC date +%H)" = "$(TZ=Asia/Shanghai date +%H)" ] && VERSION=$(date -u -d '+8 hours' +%Y.%-m.%-d.%-H%M)
git tag "v$VERSION"
git push origin "v$VERSION"
```

本地构建不注入，面板显示 `dev`。

# 面板改动约定

- 面板是 `internal/panel` 里嵌入的 `index.html` + `app.js` + `theme.js`，前端不打包、不引外链 CDN。
- 结构、样式与交互对齐 `misakano7545/workbuddy2api-panel`：左栏导航 + `.view` 视图分页 + `.acc` 表格 +
  `.veil/.dlg` 弹窗 + `#toasts` toast；新增视图复用这些组件类，不要另起一套。
- 改完至少跑 `gofmt -l .`、`go vet ./...`、`go test ./...`，再起一次 `go run ./cmd/server` 打开 `/panel/` 走一遍视图。
- CSP 是 `script-src 'self'`，页面内不能出现内联脚本或内联事件属性（`onclick=`）。
- 面板接口 HTTP 形状（JSON 字段名）是前后端契约：改字段要同步改 `app.js` 和本文档上文的面板接口列表。
