# 小澍客服渠道归因与消耗统计

小澍AI客服（电商桌面端）、微信客服工作台和企业微信工作台共用本网关。
为了让后台按渠道展示消耗、用户数和店铺数，客户端在**模型中转请求**上携带以下请求头：

| 请求头 | 取值 | 说明 |
| --- | --- | --- |
| `X-Xiaoshu-Product` | `ecommerce` / `wechat` / `wecom` | 客户端产品线 |
| `X-Xiaoshu-Channel` | `douyin` / `pdd` / `qn` / `ks` / `wx` / `xhs` / `jd` / `ali1688` / `wechat` / `wecom` | 业务渠道 |
| `X-Xiaoshu-Shop` | 128 字节以内的 `[A-Za-z0-9_.:-]` | 店铺/账号不透明标识（建议用平台店铺 ID 或哈希） |

服务端校验后写入消耗日志 `other.admin_info`：

```json
{
  "admin_info": {
    "xiaoshu_product": "ecommerce",
    "xiaoshu_channel": "douyin",
    "xiaoshu_shop": "shop-1001"
  }
}
```

说明：

- 只做管理端可见（admin scope），普通用户在自己的日志里看不到这些键。
- 非法值（未知产品/渠道、超长、含路径字符）会被丢弃，请求不受影响。
- 统计以**消耗日志**为口径（免费额度调用同样记录一次，`quota` 可能为 0）。

## 管理接口

`GET /api/wechat-service/stats/channels?start=<unix>&end=<unix>`（仅 Root）

- 默认时间窗为最近 90 天，最大 90 天。
- 返回每个渠道：调用次数、额度、折算人民币、prompt/completion/total tokens、去重用户数、去重店铺数。
- 金额换算沿用后台额度单位与美元汇率：`quota / QuotaPerUnit * USDExchangeRate`。

## 后台入口

`客服-api → 渠道消耗`（`/customer-service/channel-stats`），支持今日 / 近 7 天 / 近 30 天。
