# 小澍桌面端业务接口迁移（kfbot → 自建后台）

桌面客户端不改协议，只把 `apiBase` 指向本服务。迁移目标是让 `/auth/**` 与 `/admin/**`
在本服务上提供与 kfbot 相同的契约；账号、激活、钱包、渠道消耗统一在现有 new-api 体系内。

## 1. 契约（从客户端源码/产物还原）

### 请求头

| 头 | 说明 |
| --- | --- |
| `Authorization` | `Bearer <token>`（客户端同时发 `token` 头） |
| `token` | 原始会话 token |
| `userId` | 当前用户 ID |
| `timestamp` | 毫秒/秒时间戳字符串（客户端用 `Date.now()`） |
| `sign` | 见下 |

### 签名

```
/auth/**      sign = MD5(timestamp + path [+ "?" + sortedQuery])
/admin/**     sign = MD5(token + timestamp + path [+ "?" + sortedQuery])
```

- `sortedQuery`：参数按 key 升序，值**不做 URL 编码**后拼接；服务端需先解码再排序重建。
- 时间戳容差：本服务按 ±300 秒校验。
- 校验失败返回 401 + `{"message": "..."}`，客户端会清理登录态。

### 响应信封

- 成功：裸对象，或 `{"code":0,"message":"","data":...}`
- 失败：HTTP 4xx/5xx + `{"message":"..."}`（客户端直接展示 message）

### 登录

| 方法 | 路径 | 请求 | 说明 |
| --- | --- | --- | --- |
| POST | `/auth/sendVerifyCode` | `{phone}` | 固定码模式下无需真正下发；返回成功即可 |
| POST | `/auth/signIn` | `{phone, verifyCode, companyId?}` | 校验后台白名单 16 位固定码 |
| POST | `/auth/signInWithPassword` | `{phone, password, companyId?}` | `password = SHA-256(明文)` 的十六进制 |
| POST | `/auth/refreshToken` | `{refreshToken, userId}` | 轮换 access/refresh |

登录成功响应：

```json
{
  "token": "<64 hex>",
  "refreshToken": "<64 hex>",
  "tokenExpire": 1762900000,
  "refreshTokenExpire": 1765492000,
  "loginUserVo": {
    "user": {"id": 1, "name": "…", "phone": "+8613…", "companyId": 1},
    "company": {"id": 1, "name": "…"}
  }
}
```

## 2. 已实现（A1）

| 项 | 位置 |
| --- | --- |
| 桌面会话表 `xiaoshu_sessions` | `model/xiaoshu_session.go` |
| 桌面密码摘要表 `xiaoshu_credentials` | 同上 |
| 固定码校验 + 手机号建档 | `model/xiaoshu_session.go`（复用 `verifyPhoneLoginGrant`） |
| 登录/刷新/改密接口 | `controller/xiaoshu_auth.go` |
| 签名与时间窗中间件 | `middleware/xiaoshu_auth.go` |
| 路由挂载 `/auth`、`/admin` | `router/xiaoshu-router.go` |
| 单元测试 | `model/xiaoshu_session_test.go`、`middleware/xiaoshu_auth_test.go` |

说明：

- 复用工作台「手机号白名单 + 16 位固定码」，三端同一账号。
- 密码登录使用客户端预哈希的 SHA-256 摘要；老账号未设置桌面密码时提示改用验证码登录。
- 会话为独立表，不干扰工作台的设备会话/leasе 体系。

## 3. 接口清单（客户端实际调用 114 个）

| 资源 | 数量 | 代表路径 |
| --- | --- | --- |
| 工单 | 20 | `/admin/ticket/create`、`/admin/ticket/action/*`、`/admin/ticket/handlers` |
| AI 回复 | 8 | `/admin/{dd,ks,pdd,qn,wx,xhs,jd}/chat`、`/admin/pigeon/chatV2`、`/admin/ali1688/chat` |
| 会话/历史 | 9 | `…Chat/batchSave`、`saveSessionHistoryList`、`saveBuyerTalkList` |
| 商品/素材 | 16 | `…Product/batchSaveForCollect`、`…Material/batchSaveForCollect` |
| 店铺/账号 | 10 | `/admin/shop/queryShopList`、`/admin/shopAccount/*`、`…Shop/batchSave` |
| 经营数据 | 12 | `…ShopRecord/batchSave`、`…ShopScore/batchSave`、`…StaffRecord/batchSave` |
| 工作台 | 6 | `/admin/workbench/text-task/*` |
| 跟进/黑名单 | 4 | `/admin/followup/*`、`/admin/blacklist/*` |
| 上传/其他 | 8 | `/admin/image/uploadImage`、`/admin/file/uploadFile`、`/admin/appVersion/saveAppVersion` |

完整清单：`xiaotuo-analysis/api-inventory.json`（本机分析产物）。

## 4. 迁移阶段

| 阶段 | 内容 | 状态 |
| --- | --- | --- |
| A1 | 登录/激活/会话/签名 | ✅ 本次完成 |
| A2 | AI 回复：`/admin/{platform}/chat` + `pigeon/chatV2`，复用模型中转并写入 `X-Xiaoshu-*` 归因 | ✅ 本次完成 |
| A3 | 写入类接口：`batchSave*`、上传、心跳、黑名单 | ✅ 基础完成 |
| A4 | 读取类接口：店铺/账号列表；会话历史、订单/商品查询 | ✅ 兼容层完成（空列表） |
| A5 | 工单/申诉/工作台 | ✅ 接口全覆盖（工单创建/查询真实落库，其余兼容返回） |
| A6 | 管理后台：桌面账户、激活码、渠道消耗（渠道消耗已完成） | 部分完成 |

### A2 要点

- 请求体：`message`、`historyList`、`orderList`、`shopAccountId`、`product` 等（按平台略有差异）。
- 响应：`replyList[{type,content,imgUrl,videoUrl,...}]`、`needHuman`、`confidence`、
  `autoSend`、`sendAfterManualReplyEnabled`、`fontColor`、`intent`、`replyReason`、`replyObservation`。
- 模型调用走本服务中转（`/v1/chat/completions`），自动带
  `X-Xiaoshu-Product: ecommerce`、`X-Xiaoshu-Channel: <平台>`、`X-Xiaoshu-Shop: <店铺>`，
  渠道消耗即可在后台统计。
- 提示词与意图/置信度逻辑需要按客户端消费字段逐步对齐，先用可配置的通用提示词跑通。

### A2 实现（已落地）

| 项 | 说明 |
| --- | --- |
| 中转路由 | `POST /xiaoshu-relay/v1/chat/completions`，链：`XiaoshuAuth → TokenAuth → XiaoshuTokenOwner → Distribute → Relay` |
| 产品门禁 | `WORKBENCH_PRODUCT_ONLY` 下，带 `xiaoshu_user_id` 的请求放行（TokenAuth/Distribute 各一处） |
| 聊天接口 | `POST /admin/{platform}/chat`、`POST /admin/pigeon/chatV2`；模型默认 `deepseek-v4-pro-none`（思考关闭） |
| 渠道 | 本地后台渠道 #1 `DeepSeek-V4 (小澍)`，模型 `deepseek-v4-pro-none`、`deepseek-flash` |
| 定价 | `ModelRatio` 必须包含基名 `deepseek-v4-pro`（`-none` 会归一化到基名）；已写入本地后台 |
| 归因 | 内部中转请求带 `X-Xiaoshu-Product/Channel/Shop`，消耗日志 `admin_info` 可见 |
| 实测 | 独立端口实例：登录会话 → 中转 → DeepSeek（无 reasoning）→ 计费 2 quota → 归因 `douyin/ecommerce/shop-live-1` |

> 注意：当前 3033 运行的是打包旧二进制，新路由需按发布流程重新构建/部署后生效；
> 渠道与定价已写入其数据库，部署后即可使用。

### A3 实现（已落地）

| 能力 | 接口 |
| --- | --- |
| 平台列表 | `GET /admin/platform/getPlatformList` |
| 店铺/账号查询 | `POST /admin/shop/queryShopList`、`/admin/shopAccount/queryAccountList` |
| 店铺批次上传 | `/admin/{dd,qn,wx,ks,xhs,pdd,jd,ali1688}Shop/batchSave` → `xiaoshu_documents`，并投影到店铺列表 |
| 其它批次 | `Chat/ShopRecord/ShopScore/StaffRecord/Product/Material` 的 `batchSave*` 原样留存 |
| 账号绑定 | `POST /admin/shopAccount/autoLinkPlatformIdentity` |
| 媒体上传 | `POST /admin/image/uploadImage`、`/admin/file/uploadFile`，返回可访问的 `/xiaoshu-uploads/<随机名>` |
| 版本/进度/心跳 | `/admin/appVersion/saveAppVersion`、`/admin/dataCollect/task/progress`、`/heartbeat` |
| 黑名单 | `POST /admin/blacklist/add`、`DELETE /admin/blacklist/removeByKey` |

新增表：`xiaoshu_documents`、`xiaoshu_uploads`、`xiaoshu_blacklist`。
上传目录可用 `XIAOSHU_UPLOAD_DIR` 指定，默认 `./xiaoshu-uploads`。

### A4/A5 覆盖

客户端 114 个路径（展开后 123 个具体路径）已全部注册，覆盖检查脚本：
`D:\自动分析\tools\coverage_check.cjs`。

- **真实实现**：平台/店铺/账号、批次上传、媒体上传、黑名单、版本上报、采集心跳、工单创建与分页查询
- **兼容骨架**：订单/商品/历史等读取类返回标准空列表；工单动作/策略返回 `UNKNOWN`/空；
  导出类返回成功占位。这些接口结构可调用，但**不具备 kfbot 服务端的业务语义**
  （例如真实订单查询、智能工单草稿、申诉编排），需要后续拿到/定义业务规则再补
- 新增表：`xiaoshu_tickets`（工单信封）

## 5. 运行与验证

- `GOFLAGS=-mod=mod go build ./...`
- 单元测试：`go test ./model ./middleware -run TestXiaoshu`
- 客户端把 `xbot_api_base`（localStorage）或默认 apiBase 指向本服务地址即可切换；
  切换前请确认工作台白名单中已为该手机号签发固定码。
