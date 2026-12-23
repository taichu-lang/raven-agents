# 图片生成协议（Image Generation Protocol）

本文档描述 provider 中立的图片生成/编辑协议（`agent/llm/underlying/image.go`）以及 OpenAI
gpt-image 系列（gpt-image-2）的流式适配（`agent/llm/openai/images.go`）。

## 设计决策

### D1: typed 请求，Content 层预留演进

- `ImageGenerator` 接口接收 typed 的 `*ImageRequest`，**不**接收 `*Message`。
  OpenAI Images API 本身不是消息协议；独立调用场景下 typed 请求校验/文档/IDE 提示更友好。
- 消息层已能表达"图"本身：`DataContent`（字节）与 `URIContent`（地址）；结果侧桥接由
  `ImageResult.Contents()` 完成（逐图转成 content block，追加到 **User** 消息即可回传对话
  模型做视觉输入；providers 拒绝 assistant 消息中的图片）。
- 预留：未来接 Gemini 统一对话入口或 agent 内置编排时，引入 `image_generation_call` /
  `image_generation_result` 内容块（仿 `ToolSearchCallContent` / `ToolSearchResultContent`
  先例），`ImageRequest` 直接内嵌复用。

### D2: 流式为一等公民

生图耗时 30-90s，C 端必须流式：

- `ImageStream = iter.Seq2[*ImageChunk, error]`（对齐 `ResponseStream`）。
- `ImageChunk`：`Index`（partial 所属图片序号）、`PartialImage`（渐进预览）、`Result`
  （仅终止块，含最终图 + usage）。
- 主接口 `GenerateImageStream`；`underlying.GenerateImage` 是 collect 便捷封装（非流式 =
  collect，语义一致）。
- OpenAI adapter 只实现 `stream=true` 单一路径（generations / edits 同构）。
- `ImageRequest.PartialImages`（0-3）控制渐进预览张数；不支持 partial 的 provider 静默只发
  终止块。

## 协议形态

```go
type ImageRequest struct {
    Prompt         string            // 必填
    NegativePrompt string            // Qwen / Stability / SD
    Images         []*ImageSource    // empty = 文生图；非空 = 编辑/图生图
    Mask           *ImageSource      // OpenAI mask（须 Images 非空，PNG）
    Size           string            // "WxH" / "auto" / provider token（如 Seedream "2K"）
    AspectRatio    string            // "1:1"/"3:2"/"2:3"/"4:3"/"3:4"/"16:9"/"9:16"；与 Size 互斥
    Count          int               // 0 = provider 默认(1)
    Format         ImageFormat       // png / jpeg / webp
    Quality        ImageQuality      // auto / low / medium / high
    Background     ImageBackground   // auto / transparent / opaque
    Compression    *int              // 0-100，jpeg/webp（OpenAI）
    Watermark      *bool             // Seedream / Qwen
    Seed           *int64            // Seedream / Qwen / Stability
    Moderation     string            // OpenAI: auto/low
    InputFidelity  string            // OpenAI edits: low/high
    PartialImages  int               // 0-3 流式渐进预览
    Extra          map[string]any    // provider 参数透传（键冲突 Extra 胜）
}

type ImageSource struct {
    MediaType MediaType // image/jpeg | image/png | image/webp | image/gif
    Data      []byte    // Data / URI 恰设其一
    URI       string    // http(s) 或 data: URL
}
```

- `Quality` 是跨 provider 的档位，同时决定分辨率和推理强度，见「Quality 档位」；`Size` 显式指定时覆盖档位的分辨率。
- `Size` 保持自由格式：gpt-image-2 接受任意 WxH（16 的倍数、比例 1:3-3:1、最大 3840x2160），
  枚举无法覆盖各厂商差异。
- adapter 对不支持的 typed 字段**报错并列出字段名**（不静默丢弃），如 OpenAI 拒绝
  `NegativePrompt`/`Watermark`/`Seed`；`Extra` 是逃生口。
- `ImageResult.Images` 恒非 nil：b64 类 provider 出 `Data`，url 类 provider（未来
  Seedream `response_format=url`）出 `URI`。

## OpenAI gpt-image-2 wire 事实

参考：<https://platform.openai.com/docs/api-reference/images>（gpt-image-2 与 gpt-image-1
协议形态相同，messages api 形态）。

- `POST /v1/images/generations`：JSON body；恒返回 `b64_json`（`response_format` 被忽略）；
  响应 `ImagesResponse{Data []Image, Usage}`，`Usage` 含 input/output/total_tokens 及 text/image 明细
  （见「Usage」一节）。
- `POST /v1/images/edits`：JSON body（`images` 为对象数组，每项 `{"image_url": data URL}`；
  multipart 时字段名为 `image[]`，本实现走 JSON——均经真实 API 探测证实）；多图编辑
  ≤16 张、总计 ≤50MB；编辑默认 size 1024x1024。
- 流式（SSE）两路径同构：
  - generate：`image_generation.partial_image`（b64_json + partial_image_index）→
    `image_generation.completed`（b64_json + usage）；
  - edit：`image_edit.partial_image` → `image_edit.completed`。
  - SDK（openai-go v3.56.0）提供 `ImageGenStreamEventUnion` / `ImageEditStreamEventUnion`；
    帧解析**不用** SDK 的 ssestream——真实网关会把 JSON 负载 pretty-print 成多行（违例 SSE
    行协议，严格解码器截断报 "unexpected end of JSON input"），故用 `sse.go` 的容错帧
    迭代器（非字段续行原样拼回 data 缓冲），官方紧凑流与代理多行流同构解码。
- transparent 背景要求 png/webp；`revised_prompt` 仅 dall-e-3 返回。
- endpoint 推导：`ProviderOptions.ImageEndpoint` 优先；否则去掉 `Endpoint` 末尾的
  `/responses`（或 `/chat/completions`）后追加 `/images/<resource>`——兼容官方地址与
  OpenAI 布局的代理（如 `…/api/openai/v1/responses`）。
- 超时：生图首包 30-90s，专用 `util.NewImageClient()` **无 ResponseHeaderTimeout**，调用方
  ctx 是唯一 deadline。

## 可适配性（ImageRequest 字段 → 各厂商参数）

| 字段 | OpenAI gpt-image-2 | Gemini image | Seedream (Ark) | Qwen-Image (DashScope) | Stability |
|---|---|---|---|---|---|
| Prompt | prompt | text part | prompt | input.prompt | prompt |
| NegativePrompt | 报错（走 Extra） | negativePrompt | — | negative_prompt | negative_prompt |
| Images | edits images[{image_url}] | `input` 的 image 块，base64 或 URL，最多 14 张 | image[] | base image | init image |
| Mask | mask data URL | 黑白 PNG + `annotations`（仅 gemini-nano-banana-3，v1beta） | — | mask | mask（inpaint） |
| Size | size（任意 WxH） | `image_size`：512/1K/2K/4K/8K，不支持 WxH | size 自由/"2K" | size 枚举 | — |
| AspectRatio | 按 Quality 档位映射尺寸 | `aspect_ratio` | 由 size 推导 | 由 size 推导 | aspect_ratio |
| Count | n | 仅 1，大于 1 报错 | n/sequential | n | 单次 1（循环） |
| Format | output_format | `mime_type`：png/jpeg | response_format↔URI | — | output_format |
| Quality | 见「Quality 档位」 | 见「Quality 档位」 | — | — | — |
| Background/Compression | 同名 | Background 同名 | 报错 | 报错 | 报错 |
| Watermark/Seed | 报错（走 Extra） | addWatermark/seed | watermark/seed | watermark/seed | seed |
| Moderation/InputFidelity | 同名 | 报错（auto 除外） | 报错 | 报错 | 宽松映射 |
| PartialImages | partial_images(0-3) | 不支持则只发终止块 | 同左 | 同左 | 同左 |
| Extra | 合并 body | generationConfig | body | parameters | form |

Gemini 适配在 `generative/gemini/images.go`，走 Interactions API（与文本相同），生成和编辑共用一个 endpoint：
`BaseURL` 下的 `/v1beta/interactions`，由 SDK 拼接，不使用 `ImageGenPath`、`ImageEditPath`。
`ImageRequest.Mask` 以全透明像素表示可编辑区域，发送前转换为 Gemini 要求的黑白图（白色可编辑）。思考过程中的草图不作为结果返回。

## Quality 档位

`ImageQuality` 用一个参数权衡画质与耗时，各 adapter 映射为自己的参数。空值和 `auto` 使用模型默认值。

| 档位 | 定位 | OpenAI `size` | OpenAI `quality` | OpenAI `complexity` | Gemini `image_size` | Gemini `thinking_level` |
|---|---|---|---|---|---|---|
| `low` | 最快，草稿 | 1K，见下表 | low | low | 1K | minimal |
| `medium` | 均衡 | 2K，见下表 | medium | medium | 2K | 模型默认 |
| `high` | 最慢，成品 | 同 `medium` | high | high | 2K | high |

OpenAI 按宽高比映射的尺寸（竖版为宽高对调）；Gemini 直接使用 `aspect_ratio`：

| 分辨率 | 1:1 | 3:2 / 2:3 | 4:3 / 3:4 | 16:9 / 9:16 |
|---|---|---|---|---|
| 1K（`low` 和默认） | 1024x1024 | 1536x1024 | 1152x864 | 1280x720 |
| 2K（`medium` 和 `high`） | 1920x1920 | 2304x1536 | 2048x1536 | 2560x1440 |

- `complexity` 仅 gpt-image-2.6 支持，且默认为 high，因此低档位需要显式调低。
- gpt-image-2 之前的模型只支持 1:1、3:2 和 2:3 的 1K 尺寸，各档位相同，其他宽高比报错。
- `thinking_level` 仅在 catalog 的 `reasoning_options` 包含该值时发送。
- `high` 不使用 4K：耗时为分钟级，且图片过大，不适合回传给模型。需要时用 `Size` 指定。
- 图片模式未指定 `AspectRatio` 时，新图默认 1:1；编辑图片时由模型决定，避免改变原图构图，此时 OpenAI 的档位只影响
  `quality` 和 `complexity`。

## Usage

text 和 image token 的单价不同，`UsageContent` 分开记录。每个模态都遵循 [architecture.md](architecture.md) 的
「Usage 计数原则」，即 input / output / cache_read / cache_write 互不重叠：

- 顶层字段（嵌入的 `ModalityUsage`）是 text 用量，以及上游未按模态拆分的用量（如对话模型读取的图片）。
- `Image *ModalityUsage` 是 image 用量，**不包含**在顶层字段中；上游未拆分时为 nil。
- `Total` 是所有模态的总和。

| 字段 | OpenAI | Gemini |
|---|---|---|
| `Image.Input` | `input_tokens_details.image_tokens` | `input_tokens_by_modality` 的 image − `Image.CacheRead` |
| `Image.Output` | `output_tokens_details.image_tokens` | `output_tokens_by_modality` 的 image |
| `Image.CacheRead` | — | `cached_tokens_by_modality` 的 image |
| `Input` | `input_tokens_details.text_tokens` | `input_tokens_by_modality` 的 text − `CacheRead` |
| `CacheRead` | — | `cached_tokens_by_modality` 的 text |
| `Output` | `output_tokens_details.text_tokens` | `output_tokens_by_modality` 的 text + `total_thought_tokens` |
| `Reasoning` | — | `total_thought_tokens` |
| `Total` | `total_tokens` | `total_tokens` |

示例：

```json
{"type":"usage","input":44,"image":{"input":1024,"output":515},"total":1583}
{"type":"usage","input":45,"output":2049,"reasoning":2049,"image":{"output":1120},"total":3214}
```

两家都只读取上游的明细，不做兜底：缺失的明细和其他模态（如 document）只计入 `Total`。各项之和与 `Total` 不一致时打
warn 日志；Gemini 还会检查缓存明细与 `total_cached_tokens` 是否一致。

`total_tokens` 为 0 时 usage 为 nil。OpenAI SDK 的流式事件类型没有 `output_tokens_details`，因此从原始 JSON 解码。

## 边界

- 显式不做：agent 工具集成（本期仅独立 provider 接口）、multipart 上传、非 OpenAI adapter。
- `URIContent` 曾是无 MarshalJSON 的残桩（编译期不满足 `MessageContent` 接口），已补齐：
  JSON tags + type discriminator + `NewURIContent` + 反序列化分支。图片地址输入做图片理解的
  语义经 `inputContentFromUser` 映射为 `input_image`（http(s)/data: URL 直通）。
- 示例：`examples/01-get-started/05_generate_image`（流式生成 → 编辑 → 视觉回传）。
