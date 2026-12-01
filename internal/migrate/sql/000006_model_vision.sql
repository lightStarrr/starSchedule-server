-- 图片理解能力：unknown 表示尚未探测，none 表示不支持，supported 表示支持。
ALTER TABLE ai_provider_models
    ADD COLUMN IF NOT EXISTS vision_mode text NOT NULL DEFAULT 'unknown';

ALTER TABLE ai_provider_models
    ADD CONSTRAINT ai_provider_models_vision_mode_check
        CHECK (vision_mode IN ('unknown', 'none', 'supported'));
