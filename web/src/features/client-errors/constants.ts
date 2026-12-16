/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
export const CLIENT_ERROR_CODES = [
  'DURATION_NOT_SUPPORTED',
  'AUDIO_NOT_SUPPORTED',
  'SHOT_DURATION_UNSUPPORTED',
  'MODEL_NOT_AVAILABLE',
  'INVALID_ARGUMENT',
  'CREATIVE_VIDEO_INTENT_UNAVAILABLE',
  'CREATIVE_SUBMISSION_UNKNOWN',
  'TRANSPORT_TIMEOUT',
  'LOCAL_SAVE_FAILED',
  'QUEUE_WAIT_TIMEOUT',
  'TASK_FAILED',
] as const
export const CLIENT_ERROR_TOOLS = [
  'generate_video',
  'generate_video_project',
  'generate_image',
  'generate_image_project',
] as const
export const CLIENT_ERROR_STAGES = [
  'preflight',
  'submit',
  'query',
  'local-save',
] as const
export const CLIENT_ERROR_CODE_LABELS = {
  DURATION_NOT_SUPPORTED: 'Duration is not supported',
  AUDIO_NOT_SUPPORTED: 'Audio option is not supported',
  SHOT_DURATION_UNSUPPORTED: 'Shot duration is not supported',
  MODEL_NOT_AVAILABLE: 'Model is not available',
  INVALID_ARGUMENT: 'Invalid tool argument',
  CREATIVE_VIDEO_INTENT_UNAVAILABLE: 'Could not verify the video request',
  CREATIVE_SUBMISSION_UNKNOWN: 'Submission status is unknown',
  TRANSPORT_TIMEOUT: 'Client transport timed out',
  LOCAL_SAVE_FAILED: 'Local save failed',
  QUEUE_WAIT_TIMEOUT: 'Queue wait limit reached',
  TASK_FAILED: 'Task failed',
} as const
export const CLIENT_ERROR_STAGE_LABELS = {
  preflight: 'Preflight',
  submit: 'Submit',
  query: 'Query',
  'local-save': 'Local save',
} as const
