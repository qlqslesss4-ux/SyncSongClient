# SyncSongClient

基于 Go 和 Fyne 的桌面歌单同步客户端。程序从 `/api/song` 分页读取已完成歌曲，并将歌曲名、原始 `create_time` 和 `db_id` 提交到目标服务。

## 本地配置

程序使用可执行文件同目录（macOS `.app` 则为应用所在目录）的 `config.json`：

```json
{
  "song_list_url": "http://127.0.0.1:33452/api/song",
  "push_url": "https://example.com/api/update_song_request_history_xxx",
  "target_time": ""
}
```

`target_time` 为空时每页查询 100 条；非空时每页查询 20 条。游标按 UTC+8 的 `create_time` 日期记录。

## 配置签名密钥

真实 HMAC 密钥不会提交到 Git。开发或构建前请创建本地密钥文件：

```bash
cp secret_local.go.example secret_local.go
cp server/secret_local.go.example server/secret_local.go
```

然后分别将文件中的占位内容替换为相同的真实密钥。这两个文件已被 `.gitignore` 排除。

## 测试与运行

```bash
go test ./...
go run .
```

启动本地接收服务：

```bash
go run ./server
```

