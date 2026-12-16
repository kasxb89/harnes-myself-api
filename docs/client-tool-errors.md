# 客户端创作工具错误上报

客户端遇到创作失败、提交结果未知、排队超时或文件保存问题时，可通过当前产品登录会话上报一次结构化记录。记录标记为 `source=client`。它只说明客户端观察到了这一情况，不能作为上游拒绝、扣款或退款的凭据。上报失败时继续原工作流，不重新提交生成请求。

## 上报

`POST /api/client-errors` 使用当前账户的 API 基址和有效登录会话。带有公网前缀时路径为 `/harness/api/client-errors`。个人访问令牌、模型密钥和旧式管理令牌无法调用此接口。

```json
{"tool":"generate_video_project","code":"SHOT_DURATION_UNSUPPORTED","stage":"preflight","model":"MiniMax-H3"}
```

- 请求使用 `application/json`，可附 `charset=utf-8`。请求体最多 2048 字节，不接受压缩、重复字段、大小写别名、空值、未知字段或尾随 JSON。
- `tool` 必填，可选 `generate_video`、`generate_video_project`、`generate_image`、`generate_image_project`。
- `stage` 和 `code` 必须按下表搭配。可选的 `model` 须与服务端能力表中已知的型号精确匹配，最长 255 字符。无法确认型号时省略。
- 账号由会话确定，时间由服务端记录。不得发送提示词、素材、文件路径、错误原文、令牌、请求编号或任务编号。

| 阶段 | 可用错误码 |
| --- | --- |
| `preflight` | `DURATION_NOT_SUPPORTED`、`AUDIO_NOT_SUPPORTED`、`SHOT_DURATION_UNSUPPORTED`、`MODEL_NOT_AVAILABLE`、`INVALID_ARGUMENT`、`CREATIVE_VIDEO_INTENT_UNAVAILABLE` |
| `submit` | `CREATIVE_SUBMISSION_UNKNOWN`、`TRANSPORT_TIMEOUT` |
| `query` | `TRANSPORT_TIMEOUT`、`QUEUE_WAIT_TIMEOUT`、`TASK_FAILED` |
| `local-save` | `LOCAL_SAVE_FAILED` |

每位用户每 60 秒最多上报 30 次，单独计数。成功返回 HTTP 200，`data` 包含 `received_at`（Unix 秒）和 `source`。无效字段、超长请求、不支持的格式和限流分别返回 400、413、415 和 429。

## 管理查询

`GET /api/client-errors` 要求管理员登录且具备 `diagnostics.read` 权限。管理页位于 `/client-errors`。

查询支持 `p`（默认 1，最大 1000000）、`page_size`（默认 20，最大 100）、`username`、`model`、`code` 和 `stage`。使用 `start_timestamp`、`end_timestamp` 按 Unix 秒筛选，默认最近 7 天，最长 31 天，结束时间不得晚于服务端当前时间。每个参数最多传一次。

返回的 `data` 含 `page`、`page_size`、`total` 和 `items`。每条记录展示服务端编号、接收时间、来源、账号、工具、错误码、阶段和已知型号。ClickHouse 使用分页展示编号。

记录复用现有日志表的类型 8，无需新增表或列。媒体运营统计单独计入客户端事件，常规调用日志和导出排除这类记录。上报接口不调用模型，不修改任务、余额或退款记录。
