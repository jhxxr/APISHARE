# 本地开发与测试

Go 版本与依赖以根目录 `go.mod` 为准。构建入口为 `./cmd/apishare`。

在仓库根目录执行：

```bash
bash scripts/check.sh
```

该命令与 CI 共用，执行 Go 测试、`go vet`、前端 Node 测试、评估门禁 Python 测试及无 CGO 构建。需要 Go、Node.js、Python 3 和 Bash；Windows 可使用 Git Bash。

## 可选集成夹具

```bash
go run ./cmd/mockupstream -addr :18081 -name mockA
```

真实 Codex 工具回路需要本地已安装 Codex，不包含在默认离线检查中：

```bash
export APISHARE_CODEX_BINARY="codex"
go test ./cmd/apishare -run 'TestCodexCLIResponses(ToolLoop|WebSocketToolLoop)$' -v -count=1
```
