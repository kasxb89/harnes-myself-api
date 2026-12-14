// Billable dimensions differ per model family: only MiniMax-H3 charges for
// input media, and each family renders its own set of output resolutions.
const VIDEO_SECONDS_FIELD = {
  type: "number",
  unit: "second",
  description: { en: "Video generation unit price", zh: "视频生成单价" },
};

const RESOLUTION_DESCRIPTION = { en: "Output video resolution", zh: "输出视频分辨率" };

// Metaso extends H3 to 30s (2K stays 15s). Other H3 suppliers keep their original limits.
const H3_USAGE_SCHEMA = {
  seconds: VIDEO_SECONDS_FIELD,
  resolution: {
    enum: ["480P", "768P", "1080P", "2K"],
    description: RESOLUTION_DESCRIPTION,
  },
  long_video: { type: "boolean", description: { en: "Whether long video pricing applies", zh: "是否使用长视频计价" } },
  // Input image count (estimated at submit, actual on completion).
  input_images: {
    type: "number",
    unit: "count",
    description: { en: "Input image unit price", zh: "输入图片单价" },
  },
  // Input video duration in seconds (reserved at the request maximum, actual on completion).
  input_video_seconds: {
    type: "number",
    unit: "second",
    description: { en: "Input video unit price", zh: "输入视频单价" },
  },
};

// MiniMax-H3-Max allows duration 5 to 15 and renders 480P or 768P.
const H3_MAX_USAGE_SCHEMA = {
  seconds: VIDEO_SECONDS_FIELD,
  input_images: H3_USAGE_SCHEMA.input_images,
  input_video_seconds: H3_USAGE_SCHEMA.input_video_seconds,
  resolution: {
    enum: ["480P", "768P"],
    description: RESOLUTION_DESCRIPTION,
  },
};

// Hailuo 2.3 and 2.3-Fast allow duration 6 or 10 at 768P or 1080P.
const HAILUO_23_USAGE_SCHEMA = {
  seconds: VIDEO_SECONDS_FIELD,
  resolution: {
    enum: ["768P", "1080P"],
    description: RESOLUTION_DESCRIPTION,
  },
};

// Hailuo 02 keeps the 2.3 durations and adds 512P.
const HAILUO_02_USAGE_SCHEMA = {
  seconds: VIDEO_SECONDS_FIELD,
  resolution: {
    enum: ["512P", "768P", "1080P"],
    description: RESOLUTION_DESCRIPTION,
  },
};

// The 01 series renders 720P only, at a fixed duration of 6 seconds, so no
// other dimension can change its price.
const HAILUO_01_USAGE_SCHEMA = {
  seconds: VIDEO_SECONDS_FIELD,
};

// MiniMax serves MiniMax-H3 on its /v2 video API and every other model on /v1.
const H3_MODEL = "MiniMax-H3";
// The models of that API, their resolutions from the cheapest to the dearest
// (platform.minimax.io/docs/api-reference/video-generation-v2-create).
const H3_SPECS = {
  "MiniMax-H3": { minDuration: 4, resolutions: ["768P", "2K"] },
  "MiniMax-H3-Max": { minDuration: 5, resolutions: ["480P", "768P"] },
};
const H3_MODELS = Object.keys(H3_SPECS);
const V1_MODELS = [
  "MiniMax-Hailuo-2.3",
  "MiniMax-Hailuo-2.3-Fast",
  "MiniMax-Hailuo-02",
  "T2V-01-Director",
  "T2V-01",
  "I2V-01-Director",
  "I2V-01-live",
  "I2V-01",
  "S2V-01",
];

// Vendor fields the OpenAI-style requests carry in metadata; the MiniMax body
// has them at the top level. aigc_watermark is a field of MiniMax's China API
// (platform.minimaxi.com).
const V1_METADATA_FIELDS = ["prompt_optimizer", "fast_pretreatment", "aigc_watermark", "first_frame_image", "last_frame_image", "subject_reference"];
const H3_METADATA_FIELDS = ["aigc_watermark"];

// MiniMax's /v1 status codes for the statuses the gateway answers with
// (platform.minimax.io/docs/api-reference/errorcode). /v1 answers HTTP 200
// with the code in base_resp.
const V1_ERROR_CODES = { 400: 2013, 401: 1004, 403: 1004, 404: 2013, 413: 2013, 429: 1002 };
// The /v2 error types by HTTP status.
const V2_ERROR_TYPES = { 401: "authorized_error", 402: "insufficient_balance_error", 403: "authorized_error", 422: "unprocessable_entity_error", 429: "rate_limit_error" };

export const meta = {
  apiVersion: 1,
  key: "hailuo",
  name: "Hailuo Video",
  icon: "Hailuo.Color",
  description: {
    en: "MiniMax Hailuo video generation (text-to-video, image-to-video, and MiniMax-H3 multimodal reference)",
    zh: "MiniMax 海螺视频生成（文生视频、图生视频、MiniMax-H3 多模态参考生视频）",
  },
  version: "1.5.0-harnes.1",
  author: { name: "QuantumNous" },
  channelTypes: [35],
  models: H3_MODELS.concat(V1_MODELS),
  fetchMode: "per_task",
  upstreams: ["vendor", "new_api"],
  // Fallback for a channel alias that resolves to more than one model: the
  // union of every family's fields and resolutions.
  usageSchema: Object.assign({}, H3_USAGE_SCHEMA, {
    resolution: {
      enum: ["480P", "512P", "768P", "720P", "1080P", "2K"],
      description: RESOLUTION_DESCRIPTION,
    },
  }),
  usageExamples: [
    { label: "2.3/02 768P 6s", facts: { seconds: 6, resolution: "768P", input_images: 0, input_video_seconds: 0, long_video: false } },
    { label: "2.3/02 768P 10s", facts: { seconds: 10, resolution: "768P", input_images: 0, input_video_seconds: 0, long_video: false } },
    { label: "2.3/02 1080P 6s", facts: { seconds: 6, resolution: "1080P", input_images: 0, input_video_seconds: 0, long_video: false } },
    { label: "02 512P 6s", facts: { seconds: 6, resolution: "512P", input_images: 0, input_video_seconds: 0, long_video: false } },
    { label: "02 512P 10s", facts: { seconds: 10, resolution: "512P", input_images: 0, input_video_seconds: 0, long_video: false } },
    { label: "01-series 720P 6s", facts: { seconds: 6, resolution: "720P", input_images: 0, input_video_seconds: 0, long_video: false } },
    { label: "H3 768P 5s", facts: { seconds: 5, resolution: "768P", input_images: 0, input_video_seconds: 0, long_video: false } },
    { label: "H3 2K 5s · 9 images", facts: { seconds: 5, resolution: "2K", input_images: 9, input_video_seconds: 0, long_video: false } },
    { label: "H3 2K 5s · input video", facts: { seconds: 5, resolution: "2K", input_images: 0, input_video_seconds: 15, long_video: false } },
  ],
  usageProfiles: [
    {
      models: ["MiniMax-H3"],
      schema: H3_USAGE_SCHEMA,
      examples: [
        { label: "H3 768P 5s", facts: { seconds: 5, resolution: "768P", input_images: 0, input_video_seconds: 0, long_video: false } },
        { label: "H3 2K 5s", facts: { seconds: 5, resolution: "2K", input_images: 0, input_video_seconds: 0, long_video: false } },
        { label: "H3 2K 5s · 9 images", facts: { seconds: 5, resolution: "2K", input_images: 9, input_video_seconds: 0, long_video: false } },
        { label: "H3 2K 5s · input video", facts: { seconds: 5, resolution: "2K", input_images: 0, input_video_seconds: 15, long_video: false } },
      ],
    },
    {
      models: ["MiniMax-H3-Max"],
      schema: H3_MAX_USAGE_SCHEMA,
      examples: [
        { label: "H3-Max 480P 5s", facts: { seconds: 5, resolution: "480P", input_images: 0, input_video_seconds: 0 } },
        { label: "H3-Max 768P 5s", facts: { seconds: 5, resolution: "768P", input_images: 0, input_video_seconds: 0 } },
        { label: "H3-Max 768P 5s · 9 images", facts: { seconds: 5, resolution: "768P", input_images: 9, input_video_seconds: 0 } },
        { label: "H3-Max 768P 5s · input video", facts: { seconds: 5, resolution: "768P", input_images: 0, input_video_seconds: 15 } },
      ],
    },
    {
      models: ["MiniMax-Hailuo-2.3", "MiniMax-Hailuo-2.3-Fast"],
      schema: HAILUO_23_USAGE_SCHEMA,
      examples: [
        { label: "2.3 768P 6s", facts: { seconds: 6, resolution: "768P" } },
        { label: "2.3 768P 10s", facts: { seconds: 10, resolution: "768P" } },
        { label: "2.3 1080P 6s", facts: { seconds: 6, resolution: "1080P" } },
      ],
    },
    {
      models: ["MiniMax-Hailuo-02"],
      schema: HAILUO_02_USAGE_SCHEMA,
      examples: [
        { label: "02 512P 6s", facts: { seconds: 6, resolution: "512P" } },
        { label: "02 512P 10s", facts: { seconds: 10, resolution: "512P" } },
        { label: "02 768P 6s", facts: { seconds: 6, resolution: "768P" } },
        { label: "02 768P 10s", facts: { seconds: 10, resolution: "768P" } },
        { label: "02 1080P 6s", facts: { seconds: 6, resolution: "1080P" } },
      ],
    },
    {
      models: ["T2V-01-Director", "T2V-01", "I2V-01-Director", "I2V-01-live", "I2V-01", "S2V-01"],
      schema: HAILUO_01_USAGE_SCHEMA,
      examples: [{ label: "01-series 720P 6s", facts: { seconds: 6 } }],
    },
  ],
  // MiniMax request and response bodies, for clients and for a downstream New
  // API gateway, at MiniMax's own paths; the gateway also serves each under
  // /hailuo. The /v1 query reads the task id from the query string, as MiniMax
  // does. /hailuo/v1/query/video_generation/:task_id is the address earlier
  // gateways serve it at, which a downstream gateway polls.
  routes: [
    { method: "POST", path: "/v1/video_generation", type: "submit", decode: "createTask", render: "taskCreated", models: V1_MODELS },
    { method: "GET", path: "/v1/query/video_generation", type: "query", taskIdParam: "task_id", render: "taskStatus" },
    { method: "GET", path: "/hailuo/v1/query/video_generation/:task_id", type: "query", render: "taskStatus" },
    // The video of a /v1 task, under the file id its query reports.
    { method: "GET", path: "/v1/files/retrieve", type: "query", taskIdParam: "file_id", render: "fileRetrieve" },
    { method: "POST", path: "/v2/video_generation", type: "submit", decode: "createH3Task", render: "taskCreated", models: H3_MODELS },
    { method: "GET", path: "/v2/query/video_generation/:task_id", type: "query", render: "h3TaskStatus" },
  ],
  protocols: [{ name: "openai_responses", supports: ["stream", "sync", "background"] }, "openai_video"],
};

function trimmed(value) {
  return String(value || "").trim();
}

function plainObject(value) {
  return value && typeof value === "object" && !Array.isArray(value) ? value : null;
}

// The members of source that hold a value.
function definedFields(source, keys) {
  const fields = {};
  for (const key of keys) {
    if (source[key] !== undefined && source[key] !== null) fields[key] = source[key];
  }
  return fields;
}

// On a New API channel the same plugin answers on another gateway, which
// serves the MiniMax wire format under /hailuo, the form every gateway release
// serves.
function viaGateway(ctx) {
  return Boolean(ctx.upstream && ctx.upstream.kind === "new_api");
}

function apiRoot(ctx) {
  return ctx.baseUrl + (viaGateway(ctx) ? "/hailuo" : "");
}

function isModernHailuo(model) {
  return model === "MiniMax-Hailuo-2.3" || model === "MiniMax-Hailuo-2.3-Fast" || model === "MiniMax-Hailuo-02";
}

function defaultResolution(model) {
  if (model === "MiniMax-Hailuo-2.3" || model === "MiniMax-Hailuo-2.3-Fast" || model === "MiniMax-Hailuo-02") return "768P";
  return "720P";
}

function resolutionFor(size, model) {
  const value = String(size || "");
  if (value.includes("1080")) return "1080P";
  if (value.includes("768")) return "768P";
  if (value.includes("720")) return isModernHailuo(model) ? "768P" : "720P";
  if (value.includes("512")) return "512P";
  return defaultResolution(model);
}

function outboundDuration(req) {
  const n = Number(req && req.duration);
  if (Number.isFinite(n) && n > 0) return n;
  return 6;
}

function outboundResolution(req, model) {
  if (req && req.resolution) return resolutionFor(req.resolution, model);
  const metadata = (req && req.metadata) || {};
  if (metadata.resolution) return resolutionFor(metadata.resolution, model);
  if (req && req.size) return resolutionFor(req.size, model);
  return defaultResolution(model);
}

// The /v1 resolutions of a model and mode, the dearest last: first-and-last-frame
// generation runs only on MiniMax-Hailuo-02 and without 512P, which only its
// image-to-video renders (platform.minimax.io/docs/api-reference/video-generation-fl2v).
// A model the plugin does not list may render any of them.
function v1Resolutions(model, hasImage, hasLastFrame) {
  if (!V1_MODELS.includes(model)) return ["512P", "720P", "768P", "1080P"];
  if (!isModernHailuo(model)) return ["720P"];
  if (model === "MiniMax-Hailuo-02" && hasImage && !hasLastFrame) return ["512P", "768P", "1080P"];
  return ["768P", "1080P"];
}

// The resolution a native /v1 request is reserved for: its own when the model
// renders it, the model's default when it names none, and otherwise the
// model's dearest. The video's size settles it.
function v1NativeResolution(model, body) {
  const resolutions = v1Resolutions(model, hasHailuoImage({ metadata: body }, false), Boolean(body.last_frame_image));
  const resolution = trimmed(body.resolution).toUpperCase();
  if (resolutions.includes(resolution)) return resolution;
  if ((body.resolution === undefined || body.resolution === null) && V1_MODELS.includes(model)) return defaultResolution(model);
  return resolutions[resolutions.length - 1];
}

function hasHailuoImage(req, hasInputReferenceFile) {
  if (hasInputReferenceFile) return true;
  const metadata = (req && req.metadata) || {};
  return Boolean(
    trimmed(req && req.input_reference) ||
    trimmed(req && req.image) ||
    (Array.isArray(req && req.images) && req.images.length) ||
    metadata.first_frame_image ||
    metadata.last_frame_image ||
    metadata.subject_reference
  );
}

const H3_MIN_DURATION = 4;
const H3_MAX_DURATION = 30;
const H3_DEFAULT_DURATION = 5;
const H3_MAX_FRAME_IMAGES = 2;
const H3_MAX_REFERENCE_IMAGES = 9;
const H3_MAX_REFERENCE_VIDEOS = 3;
const H3_MAX_REFERENCE_AUDIOS = 3;
const H3_MAX_INPUT_VIDEO_SECONDS = 15;
const H3_RATIOS = ["adaptive", "21:9", "16:9", "4:3", "1:1", "3:4", "9:16"];
const H3_PRIVATE_FILE_ERROR = "private Metaso file ids require an owned gateway asset; use URL, data URL or upload";

// MiniMax-H3 speaks the /v2 video generation contract: a multimodal `content`
// array instead of flat frame fields, an explicit `ratio`, 768P/2K resolutions,
// a task id path parameter on query, and a `{task: {...}}` query envelope.
function isH3(model) {
  return H3_MODELS.includes(model);
}

function isMetasoH3Channel(ctx) {
  // Exact configured endpoint only: no userinfo, suffix hosts, query or path tricks.
  const base = String((ctx && ctx.baseUrl) || "");
  return base === base.trim() && /^https:\/\/metaso\.cn(?::443)?\/api\/minimax\/?$/i.test(base);
}

// The host decoder does not yet know the chosen channel. Recheck the
// exact supplier, model and resolution on every submission and estimate.
function h3Duration(req, ctx, model) {
  const minimum = H3_SPECS[model].minDuration;
  const mayExtend = model === H3_MODEL && (!Object.prototype.hasOwnProperty.call(ctx, "baseUrl") || isMetasoH3Channel(ctx));
  const maximum = mayExtend && h3Resolution(req, ctx, model) !== "2K" ? H3_MAX_DURATION : 15;
  if (req.seconds !== undefined && req.duration !== undefined && Number(req.seconds) !== Number(req.duration)) {
    throw new Error(H3_MODEL + " conflicting seconds/duration values");
  }
  const raw = req.seconds === undefined ? req.duration : req.seconds;
  if (raw === undefined || raw === null || raw === "") return H3_DEFAULT_DURATION;
  const seconds = Number(raw);
  if (!Number.isInteger(seconds) || seconds < minimum || seconds > maximum) {
    throw new Error(model + " duration must be an integer between " + minimum + " and " + maximum + " seconds");
  }
  return seconds;
}

const H3_SIZE_SPECS = {
  "720x1280": { resolution: "768P", ratio: "9:16" },
  "1280x720": { resolution: "768P", ratio: "16:9" },
  "1024x1792": { resolution: "2K", ratio: "9:16" },
  "1792x1024": { resolution: "2K", ratio: "16:9" },
};
const H3_FILE_FIELDS = {
  input_reference: { type: "image_url", role: "first_frame", mimeType: "image/png", maxBytes: 20971520 },
  reference_image: { type: "image_url", role: "reference_image", mimeType: "image/png", maxBytes: 31457280 },
  reference_video: { type: "video_url", role: "reference_video", mimeType: "video/mp4", maxBytes: 52428800 },
  video_reference: { type: "video_url", role: "reference_video", mimeType: "video/mp4", maxBytes: 52428800 },
  reference_audio: { type: "audio_url", role: "reference_audio", mimeType: "audio/mpeg", maxBytes: 15728640 },
  audio_reference: { type: "audio_url", role: "reference_audio", mimeType: "audio/mpeg", maxBytes: 15728640 },
};

// Canonical names and official Metaso aliases are equivalent. Ambiguous
// simultaneous values fail before submission instead of dropping a material.
function h3Fingerprint(value) {
  if (Array.isArray(value)) return "[" + value.map(h3Fingerprint).join(",") + "]";
  if (value && typeof value === "object")
    return (
      "{" +
      Object.keys(value)
        .sort()
        .map(function (key) {
          return JSON.stringify(key) + ":" + h3Fingerprint(value[key]);
        })
        .join(",") +
      "}"
    );
  return JSON.stringify(value);
}

function h3Alias(req, keys, normalize) {
  const metadata = req.metadata || {};
  const metaso = metadata.metaso || {};
  let selected;
  for (const source of [req, metadata, metaso]) {
    for (const key of keys) {
      if (source[key] === undefined || source[key] === null || source[key] === "") continue;
      const value = normalize ? normalize(source[key]) : source[key];
      if (selected !== undefined && h3Fingerprint(selected) !== h3Fingerprint(value)) {
        throw new Error(H3_MODEL + " conflicting " + keys.join("/") + " values");
      }
      selected = value;
    }
  }
  return selected;
}

function h3PaidOptions(req) {
  const options = {};
  for (const key of ["context_ir_enabled", "fast_mode"]) {
    const value = h3Alias(req, [key]);
    if (value !== undefined && value !== false) throw new Error(H3_MODEL + " " + key + " requires separately configured pricing");
    options[key] = false;
  }
  return options;
}

function h3Resolution(req, ctx, model) {
  const explicit = h3Alias(req, ["resolution", "metaso_resolution"], function (raw) {
    return trimmed(raw).toUpperCase();
  });
  const size = trimmed(req.size);
  const pixel = H3_SIZE_SPECS[size];
  // Official explicit resolution/ratio override a size-derived default.
  const value = explicit || (pixel && pixel.resolution) || size.toUpperCase() || "768P";
  const resolutions = H3_SPECS[model].resolutions;
  if (resolutions.includes(value)) return value;
  if (model !== H3_MODEL) throw new Error(model + " resolution must be " + resolutions.join(" or "));
  if ((!ctx || !Object.prototype.hasOwnProperty.call(ctx, "baseUrl") || isMetasoH3Channel(ctx)) && ["480P", "1080P"].includes(value)) return value;
  throw new Error(H3_MODEL + " resolution must be 768P or 2K on this channel");
}

function h3MediaURL(value) {
  if (typeof value === "string" && trimmed(value)) {
    if (/^mm_file:/i.test(trimmed(value))) throw new Error(H3_PRIVATE_FILE_ERROR);
    return trimmed(value);
  }
  if (!value || typeof value !== "object" || Array.isArray(value)) throw new Error(H3_MODEL + " media input requires a URL or file reference");
  // An upstream file id belongs to a shared channel account, not necessarily
  // the current gateway user. No owned-asset resolver exists on this surface.
  if (Object.prototype.hasOwnProperty.call(value, "file_id")) throw new Error(H3_PRIVATE_FILE_ERROR);
  if (value.__fileRef) return value;
  const candidates = [];
  for (const key of ["url", "image_url"]) {
    if (value[key] !== undefined && value[key] !== null) candidates.push(h3MediaURL(value[key]));
  }
  if (!candidates.length) throw new Error(H3_MODEL + " media input requires a URL or file reference");
  if (
    candidates.some(function (candidate) {
      return h3Fingerprint(candidate) !== h3Fingerprint(candidates[0]);
    })
  ) {
    throw new Error(H3_MODEL + " conflicting media URL values");
  }
  return candidates[0];
}

function h3MediaItem(type, url, role) {
  const item = { type: type, role: role };
  item[type] = { url: h3MediaURL(url) };
  return item;
}

function h3MediaList(value) {
  if (value === undefined || value === null || value === "") return [];
  return (Array.isArray(value) ? value : [value]).map(h3MediaURL);
}

function h3ReferenceList(req, keys) {
  return h3Alias(req, keys, h3MediaList) || [];
}

function h3FrameImages(req) {
  const metadata = req.metadata || {};
  const images = h3MediaList(req.images);
  if (images.length > H3_MAX_FRAME_IMAGES) throw new Error(H3_MODEL + " accepts at most " + H3_MAX_FRAME_IMAGES + " frame images");
  const first = metadata.first_frame_image ? h3MediaURL(metadata.first_frame_image) : images[0];
  const last = metadata.last_frame_image ? h3MediaURL(metadata.last_frame_image) : images[1];
  for (let index = 0; index < images.length; index += 1) {
    const explicit = index === 0 ? first : last;
    if (h3Fingerprint(explicit) !== h3Fingerprint(images[index])) throw new Error(H3_MODEL + " conflicting frame image inputs");
  }
  const frames = [];
  if (first) frames.push(h3MediaItem("image_url", first, "first_frame"));
  if (last) frames.push(h3MediaItem("image_url", last, "last_frame"));
  return frames;
}

function validateH3Content(items) {
  let hasText = false;
  let hasFrame = false;
  let hasReference = false;
  let firstFrames = 0;
  let lastFrames = 0;
  let referenceImages = 0;
  let referenceVideos = 0;
  let referenceAudios = 0;
  let inputImages = 0;
  const media = [];
  const content = items.map(function (item) {
    if (!item || typeof item !== "object" || Array.isArray(item)) throw new Error(H3_MODEL + " content items must be objects");
    const role = trimmed(item.role);
    if (item.type === "text") {
      if (trimmed(item.text)) hasText = true;
      return item;
    }
    if (!["image_url", "video_url", "audio_url"].includes(item.type)) throw new Error(H3_MODEL + " unsupported content type");
    if (Object.prototype.hasOwnProperty.call(item, "file_id")) throw new Error(H3_PRIVATE_FILE_ERROR);
    const payload = item[item.type];
    const url = h3MediaURL(payload);
    const normalized = Object.assign({}, item);
    normalized[item.type] = Object.assign({}, payload && typeof payload === "object" ? payload : {}, { url: url });
    if (typeof url === "object") media.push(url.__fileRef);
    if (item.type === "image_url") {
      inputImages += 1;
      if (!role || role === "first_frame") {
        firstFrames += 1;
        hasFrame = true;
      } else if (role === "last_frame") {
        lastFrames += 1;
        hasFrame = true;
      } else if (role === "middle_frame") {
        hasFrame = true;
      } else if (role === "reference_image") {
        referenceImages += 1;
        hasReference = true;
      } else throw new Error(H3_MODEL + " unsupported image role");
    } else if (item.type === "video_url") {
      if (role && role !== "reference_video") throw new Error(H3_MODEL + " unsupported video role");
      referenceVideos += 1;
      hasReference = true;
    } else {
      if (role && role !== "reference_audio") throw new Error(H3_MODEL + " unsupported audio role");
      referenceAudios += 1;
      hasReference = true;
    }
    return normalized;
  });
  if (!hasText) throw new Error(H3_MODEL + " requires a non-empty text item");
  if (firstFrames > 1) throw new Error(H3_MODEL + " accepts at most one first_frame image");
  if (lastFrames > 1) throw new Error(H3_MODEL + " accepts at most one last_frame image");
  if (referenceImages > H3_MAX_REFERENCE_IMAGES) throw new Error(H3_MODEL + " accepts at most " + H3_MAX_REFERENCE_IMAGES + " reference images");
  if (inputImages > H3_MAX_REFERENCE_IMAGES) throw new Error(H3_MODEL + " accepts at most " + H3_MAX_REFERENCE_IMAGES + " input images");
  if (referenceVideos > H3_MAX_REFERENCE_VIDEOS) throw new Error(H3_MODEL + " accepts at most " + H3_MAX_REFERENCE_VIDEOS + " reference videos");
  if (referenceAudios > H3_MAX_REFERENCE_AUDIOS) throw new Error(H3_MODEL + " accepts at most " + H3_MAX_REFERENCE_AUDIOS + " reference audios");
  if (hasFrame && hasReference) throw new Error(H3_MODEL + " cannot mix frame images with reference media");
  if (new Set(media).size !== media.length) throw new Error(H3_MODEL + " duplicate uploaded file references are not supported");
  return content;
}

// All input surfaces share this assembly and validation for submission and
// billing. Files come from the host, never client-declared file metadata.
function h3Content(req, files) {
  const supplied =
    h3Alias(req, ["content", "metaso_content"], function (value) {
      if (!Array.isArray(value)) throw new Error("metadata.content must be an array");
      return value;
    }) || [];
  const content = supplied.slice();
  const prompt = trimmed(req.prompt);
  if (
    !content.some(function (item) {
      return item && item.type === "text" && trimmed(item.text);
    }) &&
    prompt
  ) {
    content.unshift({ type: "text", text: prompt });
  }
  for (const frame of h3FrameImages(req)) content.push(frame);
  for (const spec of [
    { keys: ["reference_image"], type: "image_url", role: "reference_image" },
    { keys: ["reference_video", "video_reference"], type: "video_url", role: "reference_video" },
    { keys: ["reference_audio", "audio_reference"], type: "audio_url", role: "reference_audio" },
  ]) {
    for (const url of h3ReferenceList(req, spec.keys)) content.push(h3MediaItem(spec.type, url, spec.role));
  }
  const uploads = files || [];
  const referenceMode =
    content.some(function (item) {
      return item && (item.type === "video_url" || item.type === "audio_url" || item.role === "reference_image");
    }) ||
    uploads.some(function (file) {
      return file.field !== "input_reference";
    }) ||
    uploads.filter(function (file) {
      return file.field === "input_reference";
    }).length > 1;
  const standard = h3Alias(req, ["input_reference", "image"], h3MediaURL);
  if (
    standard &&
    !content.some(function (item) {
      return (
        item &&
        item.type === "image_url" &&
        ["first_frame", "last_frame"].includes(item.role) &&
        h3Fingerprint(item.image_url && item.image_url.url) === h3Fingerprint(standard)
      );
    })
  )
    content.push(h3MediaItem("image_url", standard, referenceMode ? "reference_image" : "first_frame"));
  for (const file of uploads) {
    const spec = H3_FILE_FIELDS[file.field];
    if (!spec) throw new Error("unexpected file field: " + file.field);
    if (!file.ref || !String(file.ref).startsWith("request_file:")) throw new Error(H3_MODEL + " invalid uploaded file reference");
    const suppliedMime = trimmed(file.mimeType);
    const mime = !suppliedMime || suppliedMime.toLowerCase() === "application/octet-stream" ? spec.mimeType : suppliedMime;
    const category = spec.type === "image_url" ? "image/" : spec.type === "video_url" ? "video/" : "audio/";
    if (!mime.toLowerCase().startsWith(category)) throw new Error(H3_MODEL + " uploaded file MIME type does not match its media field");
    if (Number(file.size) > spec.maxBytes) throw new Error(H3_MODEL + " uploaded file exceeds its media size limit");
    content.push(
      h3MediaItem(
        spec.type,
        {
          __fileRef: file.ref,
          encoding: "dataUrl",
          mimeType: mime,
          maxBytes: spec.maxBytes,
        },
        file.field === "input_reference" && referenceMode ? "reference_image" : spec.role
      )
    );
  }
  if (!content.length) throw new Error(H3_MODEL + " requires a prompt or a media input");
  return validateH3Content(content);
}

function h3HasVisualContent(content) {
  return content.some(function (item) {
    return item && (item.type === "image_url" || item.type === "video_url");
  });
}

// Text alone is text-to-video, which needs a ratio other than adaptive; frames
// and reference media, audio alone included, default to adaptive
// (platform.minimax.io/docs/api-reference/video-generation-v2-create).
function h3TextOnly(content) {
  return !content.some(function (item) {
    return item && (item.type === "image_url" || item.type === "video_url" || item.type === "audio_url");
  });
}

// The host defaults text-to-video to 16:9. MiniMax may accept positive
// ratios outside the Metaso allowlist, but no route accepts zero dimensions.
function h3Ratio(req, content, ctx) {
  const explicit = h3Alias(req, ["ratio", "metaso_ratio"], trimmed);
  const pixel = H3_SIZE_SPECS[trimmed(req.size)];
  const metaso = isMetasoH3Channel(ctx);
  const adaptive = metaso ? h3HasVisualContent(content) : !h3TextOnly(content);
  const ratio = explicit || (pixel && pixel.ratio) || (adaptive ? "adaptive" : "16:9");
  if (ratio !== "adaptive" && !/^[1-9][0-9]*:[1-9][0-9]*$/.test(ratio)) throw new Error(H3_MODEL + " ratio must be two positive integers or adaptive");
  if (metaso && !H3_RATIOS.includes(ratio)) throw new Error(H3_MODEL + " ratio must be one of " + H3_RATIOS.join(", "));
  if (metaso && ratio === "adaptive" && !adaptive) throw new Error(H3_MODEL + " ratio adaptive requires an image or video input");
  return ratio;
}

// The content, duration and resolution MiniMax-H3 renders: those the host
// protocols build from prompt, images, size and metadata, with defaults, or a
// native body's own. MiniMax checks a native body; a duration or resolution
// it leaves out or the plugin cannot read is reserved at the dearest.
function h3Request(req, model, ctx) {
  const body = req.vendorBody;
  if (!body) {
    const content = h3Content(req, ctx.files);
    return { content: content, duration: h3Duration(req, ctx, model), resolution: h3Resolution(req, ctx, model), ratio: h3Ratio(req, content, ctx) };
  }
  const missing = body.duration === undefined || body.duration === null || body.duration === "";
  const resolutions = H3_SPECS[model].resolutions;
  const resolution = trimmed(body.resolution).toUpperCase();
  const content = validateH3Content(body.content);
  if (isMetasoH3Channel(ctx)) h3PaidOptions(body);
  h3Ratio(body, content, ctx);
  // Native /v2 is a 15-second contract. Long videos require the host
  // protocol's priced, normalized H3 request on an exact Metaso channel.
  return {
    content: content,
    duration: missing ? 15 : h3Duration(body, { baseUrl: "" }, model),
    resolution: resolutions.includes(resolution) ? resolution : resolutions[resolutions.length - 1],
  };
}

function h3QueryTask(body) {
  const task = body && typeof body === "object" && !Array.isArray(body) ? body.task : null;
  return task && typeof task === "object" && !Array.isArray(task) ? task : null;
}

function h3APIError(body) {
  const error = body && typeof body === "object" && !Array.isArray(body) ? body.error : null;
  if (!error || typeof error !== "object" || Array.isArray(error)) return null;
  const message = trimmed(error.message);
  if (!message) return null;
  const statusCode = Number(error.http_code || error.code || 0);
  return { message: message, statusCode: Number.isInteger(statusCode) ? statusCode : 0 };
}

// Older T2V-01*/I2V-01*/S2V-01 official tables disagree on 1080P support (research: 未验证).
// Keep those models permissive: duration 6 only, resolution optional. A native
// request leaves its resolution to MiniMax and passes none.
function validateHailuoCombo(model, duration, resolution, hasImage) {
  if (isH3(model)) return;
  if (model === "MiniMax-Hailuo-2.3-Fast" && !hasImage) {
    throw new Error("MiniMax-Hailuo-2.3-Fast supports image-to-video only");
  }
  if (!isModernHailuo(model)) {
    if (duration !== undefined && Number(duration) !== 6) throw new Error(model + " duration must be 6");
    return;
  }
  const n = duration === undefined ? 6 : Number(duration);
  if (n !== 6 && n !== 10) throw new Error(model + " duration must be 6 or 10");
  if (resolution === undefined) return;
  if (n === 10) {
    if (model === "MiniMax-Hailuo-02" && hasImage) {
      if (resolution !== "768P" && resolution !== "512P") throw new Error("MiniMax-Hailuo-02 duration 10 only allows resolution 768P or 512P");
      return;
    }
    if (resolution !== "768P") throw new Error(model + " duration 10 only allows resolution 768P");
    return;
  }
  const allowed = model === "MiniMax-Hailuo-02" && hasImage ? ["512P", "768P", "1080P"] : ["768P", "1080P"];
  if (allowed.indexOf(resolution) < 0) throw new Error(model + " duration 6 only allows resolution " + allowed.join(" or "));
}

function responsesInput(req) {
  const texts = [],
    images = [];
  const input = req.input;
  if (typeof input === "string") texts.push(input);
  else if (Array.isArray(input)) {
    for (const item of input) {
      if (typeof item === "string") {
        texts.push(item);
        continue;
      }
      if (!item || typeof item !== "object" || Array.isArray(item)) continue;
      const content = item.content === undefined ? [item] : Array.isArray(item.content) ? item.content : [item.content];
      for (const part of content) {
        if (typeof part === "string") {
          texts.push(part);
          continue;
        }
        if (!part || typeof part !== "object" || Array.isArray(part)) continue;
        if (["input_text", "text"].includes(part.type) && typeof part.text === "string") texts.push(part.text);
        if (["input_image", "image_url"].includes(part.type)) {
          let image = part.image_url;
          if (image && typeof image === "object") image = image.url;
          if (trimmed(image)) images.push(trimmed(image));
        }
      }
    }
  }
  return {
    prompt: texts
      .filter(function (text) {
        return trimmed(text);
      })
      .join("\n"),
    images: images,
  };
}

function responsesVideoText(ctx) {
  const artifact = ctx && ctx.artifacts && ctx.artifacts.video;
  const url = trimmed(artifact && artifact.url);
  if (!url) throw new Error("video artifact is unavailable");
  const escaped = url.replace(/&/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
  return '<video controls src="' + escaped + '"></video>';
}

function nativeBody(ctx) {
  if (!ctx.body || ctx.body.kind !== "json") throw new Error("JSON body required");
  const body = plainObject(ctx.body.value);
  if (!body) throw new Error("request body must be an object");
  if (typeof body.model !== "string" || !body.model.trim()) throw new Error("model is required");
  return body;
}

// MiniMax would call these back with its own task ids, which the gateway does
// not hand out, so a native request carrying one is refused.
function refuseCallback(body) {
  if (body.callback_url !== undefined && body.callback_url !== null) throw new Error("callback_url is not supported; query the task instead");
}

export const native = {
  // MiniMax's /v1 body, sent as is. The duration checks of the model the
  // channel sends run when the request is built; MiniMax checks the rest.
  createTask: function (ctx) {
    const body = nativeBody(ctx);
    refuseCallback(body);
    const action = hasHailuoImage({ metadata: body }, false) ? "image_to_video" : "text_to_video";
    return { kind: "submit", model: body.model, action: action, requestBody: { model: body.model, vendorBody: body } };
  },
  // MiniMax-H3's own body, sent as is for MiniMax to check.
  createH3Task: function (ctx) {
    const body = nativeBody(ctx);
    refuseCallback(body);
    if (!Array.isArray(body.content)) throw new Error("content must be an array");
    const content = validateH3Content(body.content);
    // The widest range; the request builder checks the model the channel sends.
    h3Duration(body, { baseUrl: "" }, H3_MODEL);
    return { kind: "submit", model: body.model, action: h3HasVisualContent(content) ? "image_to_video" : "text_to_video", requestBody: { model: body.model, vendorBody: body } };
  },
  // MiniMax answers /v1 with a base_resp envelope and /v2 with a bare task_id.
  taskCreated: function (ctx, task) {
    return Object.assign({}, plainObject(task.data) || {}, { task_id: task.task_id });
  },
  // A status route answers with the latest MiniMax snapshot. Before the first
  // poll that is the create response, which has no status, and the poller can
  // fail a task whose snapshot was still running; both take their status from
  // the task, so a downstream gateway reads the same state.
  taskStatus: function (ctx, task) {
    const data = plainObject(task.data) || {};
    const output = Object.assign({}, data, { task_id: task.task_id });
    // The client downloads the video through the gateway, whose
    // /v1/files/retrieve takes the task id as the file id.
    if (typeof output.file_id === "string" && trimmed(output.file_id)) output.file_id = task.task_id;
    if (task.status === "FAILURE") output.status = "Fail";
    else if (typeof data.status !== "string") output.status = task.status === "IN_PROGRESS" ? "Processing" : "Queueing";
    return output;
  },
  // The /v2 query reply, {task: {...}}. Before the first poll the task holds
  // the create reply, {task_id}, which is not part of it.
  h3TaskStatus: function (ctx, task) {
    const data = plainObject(task.data) || {};
    if (h3APIError(data)) return data;
    const current = h3QueryTask(data);
    const output = Object.assign({}, current || {}, { id: task.task_id });
    if (task.status === "FAILURE" && output.status !== "failed" && output.status !== "cancelled") {
      output.status = "failed";
      output.error = { message: task.fail_reason || "task failed" };
    } else if (!current) {
      output.status = task.status === "IN_PROGRESS" ? "running" : "queued";
    }
    return current ? Object.assign({}, data, { task: output }) : { task: output };
  },
  // /v1/files/retrieve for the file id taskStatus reports: download_url is
  // the gateway's own address for the video, which takes no credentials.
  fileRetrieve: function (ctx, task) {
    const video = (ctx.artifacts || {}).video;
    if (!video || !trimmed((plainObject(task.data) || {}).file_id)) throw new Error("artifact_not_found");
    const file = { file_id: task.task_id, filename: task.task_id + ".mp4", purpose: "video_generation", download_url: video.url };
    if (Number(task.finished_at) > 0) file.created_at = Number(task.finished_at);
    return { file: file, base_resp: { status_code: 0, status_msg: "success" } };
  },
  // /v2 answers with a typed error and the HTTP status; /v1 answers 200 with
  // MiniMax's status code in base_resp.
  error: function (ctx, error) {
    if (String(ctx.path || "").indexOf("/v2/") >= 0) {
      const type = V2_ERROR_TYPES[error.httpStatus] || (error.httpStatus >= 500 ? "server_error" : "bad_request_error");
      return { type: "error", error: { type: type, message: error.message, http_code: String(error.httpStatus) }, request_id: error.requestId || "" };
    }
    const code = V1_ERROR_CODES[error.httpStatus] || (error.httpStatus >= 500 ? 1013 : 1000);
    return { __status: 200, __body: { base_resp: { status_code: code, status_msg: error.message } } };
  },
};

export function buildSubmitRequest(ctx) {
  const req = ctx.requestBody || {};
  const model = ctx.upstreamModel;
  const metadata = req.metadata || {};
  if (isH3(model)) {
    const h3 = h3Request(req, model, ctx);
    const content = h3.content;
    const h3Body = req.vendorBody
      ? Object.assign({}, req.vendorBody, { model: model })
      : Object.assign(
          { model: model, content: content, resolution: h3.resolution, duration: h3.duration, ratio: h3.ratio },
          definedFields(metadata, H3_METADATA_FIELDS)
        );
    if (isMetasoH3Channel(ctx)) {
      if (h3Body.resolution === "480P" || h3Body.resolution === "1080P") h3Body.resolution = h3Body.resolution.toLowerCase();
      // Unquoted optional services must not be enabled by supplier defaults.
      Object.assign(h3Body, h3PaidOptions(req.vendorBody || req));
    }
    return {
      url: apiRoot(ctx) + "/v2/video_generation",
      method: "POST",
      headers: { "Content-Type": "application/json", Accept: "application/json", Authorization: "Bearer " + ctx.apiKey },
      body: h3Body,
      action: h3HasVisualContent(content) ? "image_to_video" : "text_to_video",
    };
  }
  let body;
  if (req.vendorBody) {
    const vendorBody = req.vendorBody;
    const duration = vendorBody.duration === undefined || vendorBody.duration === null ? undefined : Number(vendorBody.duration);
    validateHailuoCombo(model, duration, undefined, hasHailuoImage({ metadata: vendorBody }, false));
    body = Object.assign({}, vendorBody, { model: model });
  } else {
    body = Object.assign(
      {
        model: model,
        prompt: req.prompt || undefined,
        duration: outboundDuration(req),
        resolution: outboundResolution(req, model),
      },
      definedFields(metadata, V1_METADATA_FIELDS)
    );
  }
  return {
    url: apiRoot(ctx) + "/v1/video_generation",
    method: "POST",
    headers: { "Content-Type": "application/json", Accept: "application/json", Authorization: "Bearer " + ctx.apiKey },
    body: body,
    action: hasHailuoImage(req.vendorBody ? { metadata: req.vendorBody } : req, false) ? "image_to_video" : "text_to_video",
  };
}

export function parseSubmitResponse(ctx, resp) {
  const body = resp.body || {};
  const apiError = isH3(ctx.upstreamModel) ? h3APIError(body) : null;
  if (apiError) throw new Error(apiError.message);
  const base = body.base_resp;
  // /v1 always wraps the create response in a base_resp envelope; /v2 returns a
  // bare task_id and only adds base_resp when the call is rejected.
  if (base) {
    if (base.status_code !== 0) throw new Error(base.status_msg || "hailuo submit failed");
  } else if (!isH3(ctx.upstreamModel)) {
    throw new Error("hailuo submit failed");
  }
  if (!body.task_id) throw new Error("missing task_id");
  return { taskId: body.task_id, taskData: body };
}

export function extractUsage(ctx) {
  if (ctx.usagePurpose === "billing_ratios") return null;
  const req = ctx.requestBody || {};
  const model = ctx.upstreamModel || req.model;
  if (isH3(model)) {
    const h3 = h3Request(req, model, ctx);
    const content = h3.content;
    const facts = {
      seconds: h3.duration,
      resolution: h3.resolution,
      input_images: content.filter(function (item) {
        return item && item.type === "image_url";
      }).length,
      // Input URLs do not expose duration. Reserve the documented total limit;
      // polling replaces it with usage.input_seconds after success.
      input_video_seconds: content.some(function (item) {
        return item && item.type === "video_url";
      })
        ? H3_MAX_INPUT_VIDEO_SECONDS
        : 0,
    };
    if (model === H3_MODEL) facts.long_video = h3.duration > 15;
    return facts;
  }
  if (req.vendorBody) return { seconds: outboundDuration(req.vendorBody), resolution: v1NativeResolution(model, req.vendorBody), input_images: 0, input_video_seconds: 0, long_video: false };
  return { seconds: outboundDuration(req), resolution: outboundResolution(req, model), input_images: 0, input_video_seconds: 0, long_video: false };
}

export function buildQueryRequest(ctx) {
  // Polling carries no relay info; the host fills these identities from the
  // persisted task properties.
  const taskID = encodeURIComponent(ctx.taskId);
  let path = "/v1/query/video_generation?task_id=" + taskID;
  if (isH3(ctx.upstreamModel || ctx.model)) path = "/v2/query/video_generation/" + taskID;
  else if (viaGateway(ctx)) path = "/v1/query/video_generation/" + taskID;
  return {
    url: apiRoot(ctx) + path,
    method: "GET",
    headers: { Accept: "application/json", Authorization: "Bearer " + ctx.apiKey },
  };
}

export function parseTaskResult(ctx, body) {
  const apiError = h3APIError(body);
  // Query API rejection is an observation failure, never proof that the
  // supplier task reached a terminal state. Keep its receipt and reservation.
  if (apiError) throw new Error(apiError.message);
  const h3Task = h3QueryTask(body);
  if (h3Task) {
    if (ctx && ctx.taskId) {
      const id = h3Task.id;
      const validID = typeof id === "string" || (typeof id === "number" && Number.isSafeInteger(id) && id > 0);
      if (!validID || trimmed(id) !== trimmed(ctx.taskId)) return { status: "UNKNOWN", reason: "unrecognized H3 task identity" };
    }
    const h3Statuses = { queued: "QUEUED", running: "IN_PROGRESS", succeeded: "SUCCESS", failed: "FAILURE", cancelled: "FAILURE" };
    const h3Status = Object.prototype.hasOwnProperty.call(h3Statuses, h3Task.status) ? h3Statuses[h3Task.status] : undefined;
    if (!h3Status) {
      return { status: "UNKNOWN", reason: "unrecognized status: " + String(h3Task.status || "") };
    }
    const h3Result = { code: 0, status: h3Status, progress: h3Status === "QUEUED" ? "30%" : h3Status === "IN_PROGRESS" ? "50%" : "100%" };
    if (h3Status === "SUCCESS") {
      const url = trimmed(h3Task.content && h3Task.content.url);
      if (url) h3Result.url = url;
    }
    if (h3Status === "FAILURE") {
      h3Result.reason = trimmed(h3Task.error && h3Task.error.message) || "task " + trimmed(h3Task.status);
    }
    return h3Result;
  }
  if (ctx && isH3(ctx.upstreamModel || ctx.model)) return { status: "UNKNOWN", reason: "unrecognized H3 task response" };
  if (body.base_resp && body.base_resp.status_code !== 0) {
    return { code: body.base_resp.status_code || 0, status: "FAILURE", progress: "100%", reason: body.base_resp.status_msg || "" };
  }
  const base = body.base_resp || {};
  const statuses = { Preparing: "IN_PROGRESS", Queueing: "IN_PROGRESS", Processing: "IN_PROGRESS", Success: "SUCCESS", Fail: "FAILURE" };
  const status = Object.prototype.hasOwnProperty.call(statuses, body.status) ? statuses[body.status] : undefined;
  if (!status) {
    return { status: "UNKNOWN", reason: "unrecognized status: " + String(body.status || "") };
  }
  const progress = status === "SUCCESS" || status === "FAILURE" ? "100%" : body.status === "Processing" ? "50%" : "30%";
  const reason = status === "FAILURE" ? "task failed" : "";
  return { code: base.status_code || 0, status: status, progress: progress, reason: reason };
}

function artifactData(ctx) {
  const data = (ctx && ctx.data) || {};
  if (data.data && typeof data.data === "object" && data.data.task_id && Object.prototype.hasOwnProperty.call(data.data, "data")) return data.data.data || {};
  return data;
}

function artifactFileID(ctx) {
  return trimmed(artifactData(ctx).file_id);
}

// /v2 tasks expose a public CDN URL instead of a downloadable file id.
function h3ArtifactURL(ctx) {
  const task = h3QueryTask(artifactData(ctx));
  return task ? trimmed(task.content && task.content.url) : "";
}

export function listArtifacts(task) {
  if (task.status !== "SUCCESS") return [];
  return artifactFileID(task) || h3ArtifactURL(task) ? [{ key: "video", type: "video", mimeType: "video/mp4" }] : [];
}

export function buildContentRequest(ctx) {
  if (ctx.artifactKey !== "video") throw new Error("artifact_not_found");
  const fileID = artifactFileID(ctx);
  if (!fileID) {
    const url = h3ArtifactURL(ctx);
    if (!url) throw new Error("artifact_not_found");
    return { url: url, method: ctx.clientRequest.method, credentialless: true };
  }
  // The gateway resolves its MiniMax file itself and serves the video as the
  // artifact of its own task.
  if (viaGateway(ctx)) {
    return {
      url: ctx.baseUrl + "/v1/tasks/" + encodeURIComponent(ctx.upstreamTaskId) + "/artifacts/video/content",
      method: ctx.clientRequest.method,
      headers: { Authorization: "Bearer " + ctx.apiKey },
    };
  }
  // MiniMax serves v1 videos only through the signed download_url that
  // /v1/files/retrieve returns. The link is signed for GET, so a HEAD client
  // is served with GET as well; the host sends that client the headers only.
  const response = utils.fetch({
    url: ctx.baseUrl + "/v1/files/retrieve?file_id=" + encodeURIComponent(fileID),
    headers: { Accept: "application/json", Authorization: "Bearer " + ctx.apiKey },
  });
  if (!response.body || typeof response.body !== "object") {
    throw new Error("MiniMax file retrieve returned an unexpected response: HTTP " + response.status);
  }
  const base = response.body.base_resp || {};
  if (response.status !== 200 || base.status_code) {
    throw new Error("MiniMax file retrieve failed: " + (base.status_msg || "HTTP " + response.status));
  }
  const url = trimmed(response.body.file && response.body.file.download_url);
  if (!url) throw new Error("artifact_not_found");
  return { url: url, method: "GET", credentialless: true };
}

export function extractUsageOnComplete(ctx, _taskResult, body) {
  const h3Task = h3QueryTask(body);
  if (h3Task) {
    const resolution = trimmed(h3Task.resolution).toUpperCase();
    const facts = {};
    const model = ctx && (ctx.upstreamModel || ctx.model);
    const maxModel = model === "MiniMax-H3-Max";
    const metaso = !maxModel && isMetasoH3Channel(ctx);
    const resolutions = maxModel ? H3_SPECS[model].resolutions : H3_SPECS[H3_MODEL].resolutions;
    if (resolutions.includes(resolution) || (metaso && ["480P", "1080P"].includes(resolution))) facts.resolution = resolution;
    const maximum = metaso && resolution !== "2K" ? H3_MAX_DURATION : 15;
    const minimum = maxModel ? H3_SPECS[model].minDuration : H3_MIN_DURATION;
    const usage = h3Task.usage && typeof h3Task.usage === "object" && !Array.isArray(h3Task.usage) ? h3Task.usage : {};
    const fields = [
      { key: "seconds", value: usage.output_seconds, minimum: minimum, maximum: maximum, integer: false },
      { key: "input_images", value: usage.input_image_count, minimum: 0, maximum: H3_MAX_REFERENCE_IMAGES, integer: true },
      { key: "input_video_seconds", value: usage.input_seconds, minimum: 0, maximum: H3_MAX_INPUT_VIDEO_SECONDS, integer: false },
    ];
    // Omit malformed or out-of-contract upstream values so settlement keeps
    // the bounded submission estimate instead of accepting a new multiplier.
    for (const field of fields) {
      if (typeof field.value !== "number" && typeof field.value !== "string") continue;
      if (typeof field.value === "string" && !field.value.trim()) continue;
      const value = Number(field.value);
      if (!Number.isFinite(value) || value < field.minimum || value > field.maximum || (field.integer && !Number.isInteger(value))) continue;
      facts[field.key] = value;
    }
    return Object.keys(facts).length ? facts : null;
  }
  const width = Number((body || {}).video_width || 0);
  const height = Number((body || {}).video_height || 0);
  if (!(width > 0) || !(height > 0)) return null;
  return { resolution: resolutionFor(width + "x" + height, "") };
}

function h3Intent(ctx, req, files) {
  if (req.metadata !== undefined && (!req.metadata || typeof req.metadata !== "object" || Array.isArray(req.metadata))) {
    throw new Error("metadata must be an object");
  }
  if (req.images !== undefined && !Array.isArray(req.images)) throw new Error("images must be an array");
  const content = h3Content(req, files);
  const model = ctx.upstreamModel || ctx.model;
  const duration = h3Duration(req, ctx, model);
  h3PaidOptions(req);
  h3Resolution(req, ctx, model);
  h3Ratio(req, content, ctx);
  const requestBody = Object.assign({}, req, { model: ctx.model });
  // Only native route decoders may supply an upstream body.
  delete requestBody.vendorBody;
  if (req.seconds !== undefined || req.duration !== undefined) requestBody.duration = duration;
  return {
    kind: "submit",
    model: ctx.model,
    action: h3HasVisualContent(content) ? "image_to_video" : "text_to_video",
    requestBody: requestBody,
  };
}

export const protocols = {
  openai_responses: {
    decodeRequest: function (ctx) {
      if (!ctx.body || ctx.body.kind !== "json") throw new Error("JSON body required");
      const req = ctx.body.value;
      if (!req || typeof req !== "object" || Array.isArray(req)) throw new Error("request body must be an object");
      const model = trimmed(req.model);
      if (!model) throw new Error("model is required");
      if (req.input !== undefined && typeof req.input !== "string" && !Array.isArray(req.input)) throw new Error("input must be a string or array");
      if (req.images !== undefined && !Array.isArray(req.images)) throw new Error("images must be an array");
      if (req.metadata !== undefined && (!req.metadata || typeof req.metadata !== "object" || Array.isArray(req.metadata)))
        throw new Error("metadata must be an object");
      const input = responsesInput(req);
      const prompt = input.prompt || trimmed(req.prompt);
      if (isH3(ctx.upstreamModel || model)) {
        // Responses input does not define this plugin's video/audio references.
        // Reject misplaced material rather than silently turning it into text-only.
        for (const item of Array.isArray(req.input) ? req.input : []) {
          if (!item || typeof item !== "object" || Array.isArray(item)) continue;
          const parts = item.content === undefined ? [item] : Array.isArray(item.content) ? item.content : [item.content];
          for (const part of parts) {
            if (part && ["input_video", "input_audio", "video_url", "audio_url"].includes(part.type)) {
              throw new Error("MiniMax-H3 Responses video/audio references require metadata.content or metadata.metaso_content");
            }
          }
        }
        const normalized = Object.assign({}, req, { prompt: prompt });
        if (input.images.length) normalized.images = (req.images || []).concat(input.images);
        if (req.resolution !== undefined && req.size === undefined) normalized.size = req.resolution;
        return h3Intent(Object.assign({}, ctx, { model: model }), normalized, []);
      }
      const images = [];
      for (const image of [req.image, req.input_reference].concat(req.images || [], input.images)) {
        if (trimmed(image) && !images.includes(trimmed(image))) images.push(trimmed(image));
      }
      if (!prompt && images.length === 0) throw new Error("input is required");
      const metadata = Object.assign({}, req.metadata || {});
      if (images.length && !metadata.first_frame_image) metadata.first_frame_image = images[0];
      if (images.length > 1 && !metadata.last_frame_image) metadata.last_frame_image = images[1];
      const requestBody = { model: model, prompt: prompt, metadata: metadata };
      if (images.length) requestBody.images = images;
      if (Object.prototype.hasOwnProperty.call(req, "seconds")) requestBody.duration = req.seconds;
      else if (Object.prototype.hasOwnProperty.call(req, "duration")) requestBody.duration = req.duration;
      if (Object.prototype.hasOwnProperty.call(req, "size")) requestBody.size = req.size;
      else if (Object.prototype.hasOwnProperty.call(req, "resolution")) requestBody.size = req.resolution;
      return { kind: "submit", model: model, action: images.length ? "image_to_video" : "text_to_video", requestBody: requestBody };
    },
    renderEvents: function (ctx, task, previousState) {
      const status = String(task.status || "UNKNOWN").toUpperCase();
      const value = Number(String(task.progress || "").replace("%", ""));
      const progress = Number.isFinite(value) && value >= 0 && value <= 100 ? value : null;
      const state = { status: status, progress: progress };
      if (status === "SUCCESS") {
        const text = responsesVideoText(ctx);
        const events = previousState && previousState.status === status ? [] : [{ type: "output", data: text }];
        return { events: events, state: state, done: true };
      }
      if (status === "FAILURE")
        return { events: [{ type: "error", code: "task_failed", message: task.fail_reason || "task failed" }], state: state, done: true };
      if (previousState && previousState.status === status && previousState.progress === progress) return { events: [], state: state, done: false };
      const event = { type: "progress", message: status.toLowerCase() };
      if (progress !== null) event.progress = progress;
      return { events: [event], state: state, done: false };
    },
    renderFinal: function (ctx, _task) {
      return {
        output: [
          {
            type: "message",
            status: "completed",
            role: "assistant",
            content: [{ type: "output_text", text: responsesVideoText(ctx), annotations: [], logprobs: [] }],
          },
        ],
        metadata: { vendor: "hailuo" },
      };
    },
  },
};

const legacyRenderers = {
  openai_video: function (task) {
    const statuses = { NOT_START: "queued", SUBMITTED: "queued", QUEUED: "queued", IN_PROGRESS: "in_progress", SUCCESS: "completed", FAILURE: "failed" };
    const output = {
      id: task.task_id,
      object: "video",
      model: task.properties && task.properties.origin_model_name ? task.properties.origin_model_name : "",
      status: statuses[task.status] || "unknown",
      progress: Number(String(task.progress || "0").replace("%", "")),
      created_at: task.created_at,
    };
    if (task.updated_at) output.completed_at = task.updated_at;
    if (task.data && task.data.base_resp && task.data.base_resp.status_code !== 0) {
      output.error = { message: task.data.base_resp.status_msg, code: String(task.data.base_resp.status_code) };
    }
    return output;
  },
};

protocols.openai_video = {
  decodeRequest: function (ctx) {
    if (!ctx.body || (ctx.body.kind !== "json" && ctx.body.kind !== "multipart")) throw new Error("JSON or multipart body required");
    if (isH3(ctx.upstreamModel || ctx.model)) {
      let request;
      if (ctx.body.kind === "json") {
        if (!ctx.body.value || typeof ctx.body.value !== "object" || Array.isArray(ctx.body.value)) throw new Error("JSON object required");
        request = Object.assign({}, ctx.body.value);
      } else {
        request = {};
        for (const name of Object.keys(ctx.body.fields || {})) {
          const values = ctx.body.fields[name];
          const mediaField = ["reference_image", "reference_video", "video_reference", "reference_audio", "audio_reference"].includes(name);
          if (values.length > 1 && !mediaField) throw new Error(name + " must be provided once");
          let value = mediaField && values.length > 1 ? values.slice() : values[0];
          const encodedJSON =
            ["metadata", "content", "metaso_content", "images"].includes(name) ||
            (typeof value === "string" &&
              ["input_reference", "image", "reference_image", "reference_video", "video_reference", "reference_audio", "audio_reference"].includes(name) &&
              ["{", "["].includes(value.trim()[0]));
          if (encodedJSON) {
            try {
              value = JSON.parse(value);
            } catch {
              throw new Error(name + " must contain valid JSON");
            }
          }
          request[name] = value;
        }
      }
      return h3Intent(ctx, request, ctx.body.kind === "multipart" ? ctx.body.files || [] : []);
    }
    let req;
    let hasInputReferenceFile = false;
    if (ctx.body.kind === "json") {
      if (!ctx.body.value || Array.isArray(ctx.body.value)) throw new Error("JSON object required");
      req = Object.assign({}, ctx.body.value);
    } else {
      const first = function (name) {
        const values = (ctx.body.fields || {})[name] || [];
        if (values.length > 1) throw new Error(name + " must be provided once");
        return values[0];
      };
      req = {};
      const fields = ctx.body.fields || {};
      for (const name of Object.keys(fields)) {
        req[name] = first(name);
      }
      for (const file of ctx.body.files || []) {
        if (file.field !== "input_reference") throw new Error("unexpected file field: " + file.field);
        if (hasInputReferenceFile) throw new Error("input_reference must be provided once");
        hasInputReferenceFile = true;
      }
      if (req.metadata !== undefined) {
        let parsed;
        try {
          parsed = JSON.parse(req.metadata);
        } catch (e) {
          throw new Error("metadata must be a JSON object string");
        }
        if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) throw new Error("metadata must be a JSON object string");
        req.metadata = parsed;
      }
      if (req.seconds !== undefined) req.seconds = Number(req.seconds);
      else if (req.duration !== undefined) req.seconds = Number(req.duration);
    }
    const seconds = req.seconds === undefined ? req.duration : req.seconds;
    if (seconds !== undefined) req.duration = Number(seconds);
    if (hasInputReferenceFile) {
      req.metadata = Object.assign({}, req.metadata || {}, {
        first_frame_image: { __fileRef: "request_file:input_reference", encoding: "dataUrl", maxBytes: 20971520 },
      });
    } else {
      const image = trimmed(req.input_reference || req.image);
      if (image) {
        req.metadata = Object.assign({}, req.metadata || {});
        if (!req.metadata.first_frame_image) req.metadata.first_frame_image = image;
      }
    }
    const hasImage = hasHailuoImage(req, hasInputReferenceFile);
    const duration = req.duration === undefined ? undefined : Number(req.duration);
    const comboModel = ctx.upstreamModel || ctx.model;
    validateHailuoCombo(comboModel, duration, outboundResolution(req, comboModel), hasImage);
    // vendorBody carries a native request's own body; clients of this protocol cannot set it.
    delete req.vendorBody;
    return {
      kind: "submit",
      model: ctx.model,
      action: hasImage ? "image_to_video" : "text_to_video",
      requestBody: Object.assign({}, req, { model: ctx.model }),
    };
  },
  render: function (ctx, task) {
    return legacyRenderers.openai_video(task);
  },
};
