# A6API AI 供应商插件

把 GoNavi 的对话请求以 OpenAI 兼容的流式协议转发到 [A6API](https://a6api.ai/?auth=register&aff=oGEr) 网关，并提供独立账号面板（支持 GitHub / Google OAuth 与账号密码浏览器登录、余额查看、API Key 增删改以及按每把密钥扫描可用模型）。

## 能力

- 供应商 id：`a6api`，名称：A6API
- 默认网关：`https://a6api.cc/v1`
- 支持工具调用（`supportsTools: true`）
- 账号面板命令：`account.login`、`account.poll`、`account.status`、`account.keys`、`account.groups`、`account.listModels`、`account.createKey`、`account.updateKey`、`account.deleteKey`、`account.logout`

## 登录与安全

- Chrome 路径可通过 `GONAVI_A6API_CHROME` 覆盖
- 浏览器使用独立资料目录 `$GONAVI_PLUGIN_DATA/chrome-profile`，不读取用户日常浏览器数据
- 登录页打开 `https://a6api.ai/?auth=register&aff=oGEr`（自动跳转至 A6API 主站），支持 GitHub OAuth、Google OIDC 与账号密码登录
- 登录成功后经 CDP 读取 A6API 面板会话 Cookie 与用户 ID，以 `0600` 权限落盘到 `$GONAVI_PLUGIN_DATA/account.json`，不回显至日志或前端错误文本

## 构建与测试

```bash
go test -count=1 ./plugins/a6api-ai-provider/
go vet ./plugins/a6api-ai-provider/
go run ./cmd/buildtool \
  -manifest plugins/a6api-ai-provider/gonavi.plugin.json \
  -output plugin-dist/a6api-ai-provider \
  -zip plugin-dist/gonavi-plugin-a6api-ai-1.0.0.zip
```
