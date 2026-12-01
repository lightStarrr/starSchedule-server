package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/starschedule/server/internal/aiproxy"
	"github.com/starschedule/server/internal/crypto"
	"github.com/starschedule/server/internal/dto"
	"github.com/starschedule/server/internal/model"
	"github.com/starschedule/server/internal/respond"
	"github.com/starschedule/server/internal/store"
	"github.com/starschedule/server/internal/store/postgres"
)

func (d *Deps) providerJSON(p *model.Provider) gin.H {
	masked := "****"
	if key, err := d.Catalog.Cipher().Decrypt(p.APIKeyCipher); err == nil {
		masked = crypto.Mask(key)
	}
	return gin.H{
		"id":               p.ID.String(),
		"name":             p.Name,
		"base_url":         p.BaseURL,
		"api_key_masked":   masked,
		"enabled":          p.Enabled,
		"sort_order":       p.SortOrder,
		"timeout_seconds":  p.TimeoutSeconds,
		"last_check_at":    p.LastCheckAt,
		"last_check_ok":    p.LastCheckOK,
		"last_check_error": p.LastCheckError,
		"created_at":       p.CreatedAt.UTC(),
	}
}

// reasoningDefaultFor 返回该模型实际会下发的默认档位。
//
// 全局默认可能不在模型的档位子集里（例如全局 high、模型只有 low/medium）。
// 这里与聊天侧共用同一支 clamp，保证「接口告诉客户端的值」就是「真正会发出去的值」。
func reasoningDefaultFor(mode string, efforts []string, global string) string {
	if mode != "effort" {
		return ""
	}
	return aiproxy.ClampReasoningEffort(global, efforts)
}

// reasoningJSON 是给客户端看的思考能力描述。
func reasoningJSON(mode string, efforts []string, def string) gin.H {
	if efforts == nil {
		efforts = []string{}
	}
	return gin.H{"mode": mode, "efforts": efforts, "default": def}
}

func modelJSON(m *model.ProviderModel) gin.H {
	return gin.H{
		"id":                m.ID.String(),
		"provider_id":       m.ProviderID.String(),
		"model_id":          m.ModelID,
		"alias":             m.Alias,
		"display_name":      m.DisplayName,
		"context_window":    m.ContextWindow,
		"source":            m.Source,
		"enabled":           m.Enabled,
		"reasoning_mode":    m.ReasoningMode,
		"reasoning_efforts": m.ReasoningEfforts,
		"reasoning_default": m.ReasoningDefault,
		"vision_mode":       m.VisionMode,
		"fetched_at":        m.FetchedAt.UTC(),
	}
}

// AdminCatalog GET /api/v1/admin/ai/catalog
// 返回所有可调用的模型（供应商与模型都启用），以及当前生效的那个。
func (d *Deps) AdminCatalog(c *gin.Context) {
	ctx := c.Request.Context()
	entries, err := d.Catalog.ListEnabled(ctx)
	if err != nil {
		respond.Internal(c, "查询模型失败")
		return
	}
	current := gin.H{"id": "", "alias": ""}
	if snap, err := d.Catalog.Snapshot(ctx); err == nil {
		current = gin.H{"id": snap.ModelUUID.String(), "alias": snap.Alias}
	}
	c.JSON(http.StatusOK, gin.H{"items": entries, "active": current})
}

// ensureDefaultModel 在没有默认模型时，把刚启用的模型记为默认，
// 作为客户端不指定 model 时的兜底，避免必须手动配置才能用。
func (d *Deps) ensureDefaultModel(ctx context.Context, m *model.ProviderModel) {
	if m == nil || !m.Enabled {
		return
	}
	if _, err := d.Store.GetActive(ctx); err == nil {
		return
	}
	p, err := d.Store.GetProvider(ctx, m.ProviderID)
	if err != nil || !p.Enabled {
		return
	}
	if err := d.Store.SetActive(ctx, m.ProviderID, m.ID); err == nil {
		d.Catalog.Invalidate(ctx)
	}
}

// AdminDetectVision POST /api/v1/admin/ai/models/:id/detect-vision
func (d *Deps) AdminDetectVision(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respond.InvalidArgument(c, "模型 ID 无效")
		return
	}
	ctx := c.Request.Context()
	m, err := d.Store.GetModel(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			respond.NotFound(c, "模型不存在")
			return
		}
		respond.Internal(c, "查询模型失败")
		return
	}
	mode := d.detectAndStoreVision(ctx, m)
	if mode == "unknown" {
		respond.Error(c, http.StatusBadGateway, respond.CodeUpstreamError,
			"无法判断该模型的识图能力，请检查供应商配置或稍后重试", nil)
		return
	}
	d.Admin.Audit(ctx, adminFromAny(c), "ai.models.detect_vision", "model", m.ID.String(),
		map[string]any{"vision_mode": mode}, c.ClientIP())
	c.JSON(http.StatusOK, gin.H{"vision_mode": mode})
}

// AdminDetectReasoning POST /api/v1/admin/ai/models/:id/detect-reasoning
func (d *Deps) AdminDetectReasoning(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respond.InvalidArgument(c, "模型 ID 无效")
		return
	}
	ctx := c.Request.Context()
	m, err := d.Store.GetModel(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			respond.NotFound(c, "模型不存在")
			return
		}
		respond.Internal(c, "查询模型失败")
		return
	}
	mode, efforts := d.detectAndStore(ctx, m)
	if mode == "unknown" {
		respond.Error(c, http.StatusBadGateway, respond.CodeUpstreamError,
			"无法判断该模型的思考能力，请检查供应商配置或稍后重试", nil)
		return
	}
	d.Admin.Audit(ctx, adminFromAny(c), "ai.models.detect_reasoning", "model", m.ID.String(),
		map[string]any{"mode": mode}, c.ClientIP())
	c.JSON(http.StatusOK, gin.H{"reasoning_mode": mode, "reasoning_efforts": efforts})
}

// AdminListProviders GET /api/v1/admin/ai/providers
func (d *Deps) AdminListProviders(c *gin.Context) {
	ctx := c.Request.Context()
	providers, err := d.Store.ListProviders(ctx)
	if err != nil {
		respond.Internal(c, "查询供应商失败")
		return
	}
	items := make([]gin.H, 0, len(providers))
	for i := range providers {
		items = append(items, d.providerJSON(&providers[i]))
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// AdminCreateProvider POST /api/v1/admin/ai/providers
func (d *Deps) AdminCreateProvider(c *gin.Context) {
	var req dto.ProviderRequest
	if !respond.BindJSON(c, &req) {
		return
	}
	if req.APIKey == "" {
		respond.InvalidArgument(c, "api_key 不能为空")
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	p, err := d.Catalog.CreateProvider(c.Request.Context(), serviceProviderPayload(req, enabled))
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			respond.Error(c, http.StatusConflict, respond.CodeInvalidArgument, "供应商名称已存在", nil)
			return
		}
		d.Logger.Error("创建供应商失败", "error", err)
		respond.Internal(c, "创建失败")
		return
	}
	d.Admin.Audit(c.Request.Context(), adminFromAny(c), "ai.provider.create", "provider", p.ID.String(),
		map[string]any{"name": p.Name}, c.ClientIP())
	c.JSON(http.StatusOK, gin.H{"provider": d.providerJSON(p)})
}

// AdminUpdateProvider PATCH /api/v1/admin/ai/providers/:id
func (d *Deps) AdminUpdateProvider(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respond.InvalidArgument(c, "供应商 ID 无效")
		return
	}
	var req dto.ProviderRequest
	if !respond.BindJSON(c, &req) {
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	p, err := d.Catalog.UpdateProvider(c.Request.Context(), id, serviceProviderPayload(req, enabled), req.APIKey != "")
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			respond.NotFound(c, "供应商不存在")
			return
		}
		d.Logger.Error("更新供应商失败", "error", err)
		respond.Internal(c, "更新失败")
		return
	}
	d.Admin.Audit(c.Request.Context(), adminFromAny(c), "ai.provider.update", "provider", p.ID.String(),
		map[string]any{"name": p.Name}, c.ClientIP())
	c.JSON(http.StatusOK, gin.H{"provider": d.providerJSON(p)})
}

// AdminDeleteProvider DELETE /api/v1/admin/ai/providers/:id
func (d *Deps) AdminDeleteProvider(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respond.InvalidArgument(c, "供应商 ID 无效")
		return
	}
	if err := d.Store.DeleteProvider(c.Request.Context(), id); err != nil {
		respond.Internal(c, "删除失败")
		return
	}
	d.Catalog.Invalidate(c.Request.Context())
	d.Admin.Audit(c.Request.Context(), adminFromAny(c), "ai.provider.delete", "provider", id.String(), nil, c.ClientIP())
	c.Status(http.StatusNoContent)
}

// AdminTestProvider POST /api/v1/admin/ai/providers/:id/test
func (d *Deps) AdminTestProvider(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respond.InvalidArgument(c, "供应商 ID 无效")
		return
	}
	ok, msg := d.Catalog.TestProvider(c.Request.Context(), id)
	c.JSON(http.StatusOK, gin.H{"ok": ok, "error": msg})
}

// AdminSyncModels POST /api/v1/admin/ai/providers/:id/sync-models
func (d *Deps) AdminSyncModels(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respond.InvalidArgument(c, "供应商 ID 无效")
		return
	}
	res, err := d.Catalog.SyncModels(c.Request.Context(), id)
	if err != nil {
		d.Logger.Warn("同步模型失败", "error", err, "provider_id", id)
		respond.Error(c, http.StatusBadGateway, respond.CodeUpstreamError, "同步失败："+err.Error(), nil)
		return
	}

	models, _ := d.Store.ListModels(c.Request.Context(), id)
	items := make([]gin.H, 0, len(models))
	missing := make([]gin.H, 0)
	for i := range models {
		items = append(items, modelJSON(&models[i]))
		// 只把「上游同步来的、这次没再出现」的模型列为待清理，手动添加的不动
		if models[i].Source == "fetched" && !res.UpstreamIDs[models[i].ModelID] {
			missing = append(missing, gin.H{
				"id":           models[i].ID.String(),
				"model_id":     models[i].ModelID,
				"alias":        models[i].Alias,
				"display_name": models[i].DisplayName,
			})
		}
	}

	d.Admin.Audit(c.Request.Context(), adminFromAny(c), "ai.models.sync", "provider", id.String(),
		map[string]any{"synced": res.Synced, "missing": len(missing)}, c.ClientIP())
	c.JSON(http.StatusOK, gin.H{"synced": res.Synced, "items": items, "missing": missing})
}

// AdminGetActive GET /api/v1/admin/ai/active
func (d *Deps) AdminGetActive(c *gin.Context) {
	snap, err := d.Catalog.Snapshot(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"active": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"active": gin.H{
			"provider_id":    snap.ProviderID.String(),
			"provider_name":  snap.ProviderName,
			"model_id":       snap.ModelUUID.String(),
			"model":          snap.ModelID,
			"alias":          snap.Alias,
			"display_name":   snap.DisplayName,
			"context_window": snap.ContextWindow,
		},
	})
}

// AdminListModels GET /api/v1/admin/ai/models?provider_id=
func (d *Deps) AdminListModels(c *gin.Context) {
	ctx := c.Request.Context()
	entries, err := d.Store.ListAllModels(ctx)
	if err != nil {
		respond.Internal(c, "查询模型失败")
		return
	}

	filter := c.Query("provider_id")
	items := make([]gin.H, 0, len(entries))
	for _, e := range entries {
		if filter != "" && e.ProviderID.String() != filter {
			continue
		}
		items = append(items, gin.H{
			"id":             e.ModelUUID.String(),
			"provider_id":    e.ProviderID.String(),
			"provider_name":  e.ProviderName,
			"model_id":       e.ModelID,
			"alias":          e.Alias,
			"display_name":   e.DisplayName,
			"context_window": e.ContextWindow,
			"source":         e.Source,
			"enabled":        e.Enabled,
			// 后台模型页的「思考」列与默认强度下拉都读这三个字段，
			// 之前列表接口漏投影，导致页面恒显示「不支持」、下拉恒禁用
			"reasoning_mode":    e.ReasoningMode,
			"reasoning_efforts": e.ReasoningEfforts,
			"reasoning_default": e.ReasoningDefault,
			"vision_mode":       e.VisionMode,
			"fetched_at":        e.FetchedAt,
		})
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// detectReasoning 逐档确认上游接受的参数；不把某一档成功推广到其他档。
// 200 只能证明网关接受请求，不能证明供应商内部没有忽略该参数。
func (d *Deps) detectReasoning(ctx context.Context, m *model.ProviderModel, baseURL, apiKey string) (string, []string) {
	probeCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	accepted := []string{}
	for _, effort := range aiproxy.ReasoningEfforts {
		attemptCtx, done := context.WithTimeout(probeCtx, 12*time.Second)
		resp, err := d.AI.OpenChat(attemptCtx, baseURL, apiKey, aiproxy.BuildReasoningProbe(m.ModelID, effort))
		if err == nil {
			var body struct {
				Choices json.RawMessage `json:"choices"`
			}
			decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body)
			_ = resp.Body.Close()
			done()
			if decodeErr != nil || len(body.Choices) == 0 || body.Choices[0] != '[' {
				return "unknown", nil
			}
			accepted = append(accepted, effort)
			continue
		}
		done()
		var up *aiproxy.UpstreamError
		if errors.As(err, &up) && (up.StatusCode == http.StatusBadRequest || up.StatusCode == http.StatusUnprocessableEntity) {
			continue
		}
		d.Logger.Warn("探测思考强度失败", "model", m.ModelID, "effort", effort, "error", err)
		return "unknown", nil
	}
	if len(accepted) > 0 {
		return "effort", accepted
	}
	// 全部档位被拒绝时确认不带参数的基线可用，排除模型不可用或请求格式问题。
	resp, err := d.AI.OpenChat(probeCtx, baseURL, apiKey, aiproxy.BuildReasoningProbe(m.ModelID, ""))
	if err != nil {
		return "unknown", nil
	}
	defer resp.Body.Close()
	var body struct {
		Choices []struct {
			Message struct {
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			Details struct {
				Tokens int `json:"reasoning_tokens"`
			} `json:"completion_tokens_details"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body); err != nil || body.Choices == nil {
		return "unknown", nil
	}
	for _, choice := range body.Choices {
		if choice.Message.ReasoningContent != "" || choice.Message.Reasoning != "" {
			return "fixed", nil
		}
	}
	if body.Usage.Details.Tokens > 0 {
		return "fixed", nil
	}
	return "none", nil
}

// detectVision 通过 1x1 像素图片探测上游是否接受 image_url；
// 200 只能证明接口接受请求，部分中转网关若静默忽略图片仍需后台手动修正。
func (d *Deps) detectVision(ctx context.Context, m *model.ProviderModel, baseURL, apiKey string) string {
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	attemptCtx, done := context.WithTimeout(probeCtx, 15*time.Second)
	resp, err := d.AI.OpenChat(attemptCtx, baseURL, apiKey, aiproxy.BuildVisionProbe(m.ModelID))
	if err == nil {
		var body struct {
			Choices json.RawMessage `json:"choices"`
		}
		decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body)
		_ = resp.Body.Close()
		done()
		if decodeErr != nil || len(body.Choices) == 0 || body.Choices[0] != '[' {
			return "unknown"
		}
		return "supported"
	}
	done()

	var up *aiproxy.UpstreamError
	if !errors.As(err, &up) || (up.StatusCode != http.StatusBadRequest && up.StatusCode != http.StatusUnprocessableEntity) {
		d.Logger.Warn("探测识图能力失败", "model", m.ModelID, "error", err)
		return "unknown"
	}

	// 图片请求被 400/422 拒绝时，再发纯文本基线确认模型本身可用，避免把模型异常误标为不支持识图。
	baseResp, baseErr := d.AI.OpenChat(probeCtx, baseURL, apiKey, aiproxy.BuildReasoningProbe(m.ModelID, ""))
	if baseErr != nil {
		return "unknown"
	}
	defer baseResp.Body.Close()
	var baseBody struct {
		Choices json.RawMessage `json:"choices"`
	}
	if err := json.NewDecoder(io.LimitReader(baseResp.Body, 64<<10)).Decode(&baseBody); err != nil ||
		len(baseBody.Choices) == 0 || baseBody.Choices[0] != '[' {
		return "unknown"
	}
	return "none"
}

// detectAndStoreVision 探测识图能力并写回模型，未探测出结果时保持原状。
func (d *Deps) detectAndStoreVision(ctx context.Context, m *model.ProviderModel) string {
	p, err := d.Store.GetProvider(ctx, m.ProviderID)
	if err != nil {
		return "unknown"
	}
	apiKey, err := d.Catalog.Cipher().Decrypt(p.APIKeyCipher)
	if err != nil {
		return "unknown"
	}
	mode := d.detectVision(ctx, m, p.BaseURL, apiKey)
	if mode == "unknown" {
		return mode
	}
	if _, err := d.Store.UpdateModel(ctx, m.ID, postgres.ModelPatch{VisionMode: &mode}); err != nil {
		d.Logger.Warn("写回识图能力失败", "model", m.ModelID, "error", err)
		return "unknown"
	}
	d.Catalog.Invalidate(ctx)
	return mode
}

// detectAndStore 探测并写回模型，未探测出结果时保持原状。
func (d *Deps) detectAndStore(ctx context.Context, m *model.ProviderModel) (string, []string) {
	p, err := d.Store.GetProvider(ctx, m.ProviderID)
	if err != nil {
		return "unknown", nil
	}
	apiKey, err := d.Catalog.Cipher().Decrypt(p.APIKeyCipher)
	if err != nil {
		return "unknown", nil
	}
	mode, efforts := d.detectReasoning(ctx, m, p.BaseURL, apiKey)
	if mode == "unknown" {
		return mode, efforts
	}
	patch := postgres.ModelPatch{
		ReasoningMode:    &mode,
		ReasoningEfforts: &efforts,
	}
	if _, err := d.Store.UpdateModel(ctx, m.ID, patch); err != nil {
		d.Logger.Warn("写回思考强度能力失败", "model", m.ModelID, "error", err)
		return "unknown", nil
	}
	d.Catalog.Invalidate(ctx)
	return mode, efforts
}

// AdminSetDefaultModel PUT /api/v1/admin/ai/models/default
// 把某个已启用的模型设为默认模型（客户端不传 model 时使用）。
func (d *Deps) AdminSetDefaultModel(c *gin.Context) {
	var req dto.SetDefaultModelRequest
	if !respond.BindJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()

	id, err := uuid.Parse(req.ModelID)
	if err != nil {
		respond.InvalidArgument(c, "模型 ID 无效")
		return
	}
	m, err := d.Store.GetModel(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			respond.NotFound(c, "模型不存在")
			return
		}
		respond.Internal(c, "查询模型失败")
		return
	}
	if !m.Enabled {
		respond.InvalidArgument(c, "模型未启用，无法设为默认")
		return
	}
	p, err := d.Store.GetProvider(ctx, m.ProviderID)
	if err != nil || !p.Enabled {
		respond.InvalidArgument(c, "所属供应商已停用，无法设为默认")
		return
	}
	if err := d.Store.SetActive(ctx, m.ProviderID, m.ID); err != nil {
		respond.Internal(c, "设置默认模型失败")
		return
	}
	d.Catalog.Invalidate(ctx)
	d.Admin.Audit(ctx, adminFromAny(c), "ai.models.set_default", "model", m.ID.String(),
		map[string]any{"alias": m.Alias, "provider_id": m.ProviderID.String()}, c.ClientIP())
	c.JSON(http.StatusOK, gin.H{
		"model_id":    m.ID.String(),
		"provider_id": m.ProviderID.String(),
		"alias":       m.Alias,
	})
}

// AdminSetModelAvailability PUT /api/v1/admin/ai/models/availability
// 以模型为单位启停：开启时只让指定供应商那一行可用，其余供应商的同名模型关闭。
func (d *Deps) AdminSetModelAvailability(c *gin.Context) {
	var req dto.ModelAvailabilityRequest
	if !respond.BindJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()

	var selectedProvider *uuid.UUID
	if req.ProviderID != nil {
		id, err := uuid.Parse(*req.ProviderID)
		if err != nil {
			respond.InvalidArgument(c, "供应商 ID 无效")
			return
		}
		selectedProvider = &id
	}
	selected, err := d.Store.SetModelAvailability(ctx, req.ModelID, req.Enabled, selectedProvider)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			respond.NotFound(c, "模型或供应商不存在")
			return
		}
		if errors.Is(err, store.ErrConflict) {
			respond.Error(c, http.StatusConflict, respond.CodeInvalidArgument, "供应商已停用或别名冲突", nil)
			return
		}
		respond.Internal(c, "切换模型供应商失败")
		return
	}
	d.Catalog.Invalidate(ctx)
	target := uuid.Nil
	if req.Enabled {
		target = selected.ProviderID
		if selected.ReasoningMode == "unknown" {
			d.detectAndStore(ctx, selected)
		}
		if selected.VisionMode == "" || selected.VisionMode == "unknown" {
			d.detectAndStoreVision(ctx, selected)
		}
	}

	providerID := ""
	if target != uuid.Nil {
		providerID = target.String()
	}
	d.Admin.Audit(ctx, adminFromAny(c), "ai.models.availability", "model", req.ModelID,
		map[string]any{"enabled": req.Enabled, "provider_id": providerID}, c.ClientIP())
	c.JSON(http.StatusOK, gin.H{"model_id": req.ModelID, "enabled": req.Enabled, "provider_id": providerID})
}

// AdminCreateModel POST /api/v1/admin/ai/models
func (d *Deps) AdminCreateModel(c *gin.Context) {
	var req dto.ModelCreateRequest
	if !respond.BindJSON(c, &req) {
		return
	}
	providerID, _ := uuid.Parse(req.ProviderID)
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	m, err := d.Store.CreateModel(c.Request.Context(), postgresModelInput(req, providerID, enabled))
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			respond.Error(c, http.StatusConflict, respond.CodeInvalidArgument, "该模型或别名已存在", nil)
			return
		}
		respond.Internal(c, "创建失败")
		return
	}
	d.ensureDefaultModel(c.Request.Context(), m)
	c.JSON(http.StatusOK, gin.H{"model": modelJSON(m)})
}

// AdminUpdateModel PATCH /api/v1/admin/ai/models/:id
func (d *Deps) AdminUpdateModel(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respond.InvalidArgument(c, "模型 ID 无效")
		return
	}
	var req dto.ModelPatchRequest
	if !respond.BindJSON(c, &req) {
		return
	}
	if req.ReasoningDefault != nil && *req.ReasoningDefault != "" &&
		!aiproxy.IsValidReasoningEffort(*req.ReasoningDefault) {
		respond.InvalidArgument(c, "思考强度只能是 minimal / low / medium / high")
		return
	}
	if req.VisionMode != nil && !aiproxy.IsValidVisionMode(*req.VisionMode) {
		respond.InvalidArgument(c, "识图能力只能是 unknown / none / supported")
		return
	}
	// 同一个模型只允许一家供应商启用，直接 PATCH 打开会破坏这个约束
	if req.Enabled != nil && *req.Enabled {
		if cur, cerr := d.Store.GetModel(c.Request.Context(), id); cerr == nil {
			rows, _ := d.Store.ListModelsByModelID(c.Request.Context(), cur.ModelID)
			for _, r := range rows {
				if r.ID != cur.ID && r.Enabled {
					respond.InvalidArgument(c, "该模型已有启用的供应商，请用「切换供应商」而不是直接启用")
					return
				}
			}
		}
	}
	m, err := d.Store.UpdateModel(c.Request.Context(), id,
		postgresModelPatch(req))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			respond.NotFound(c, "模型不存在")
			return
		}
		if errors.Is(err, store.ErrConflict) {
			respond.Error(c, http.StatusConflict, respond.CodeInvalidArgument, "别名已被占用", nil)
			return
		}
		respond.Internal(c, "更新失败")
		return
	}
	d.Catalog.Invalidate(c.Request.Context())
	d.ensureDefaultModel(c.Request.Context(), m)
	c.JSON(http.StatusOK, gin.H{"model": modelJSON(m)})
}

// AdminBulkDeleteModels POST /api/v1/admin/ai/models/bulk-delete
func (d *Deps) AdminBulkDeleteModels(c *gin.Context) {
	var req dto.BulkDeleteModelsRequest
	if !respond.BindJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()
	deleted := 0
	for _, raw := range req.IDs {
		id, err := uuid.Parse(raw)
		if err != nil {
			continue
		}
		if err := d.Store.DeleteModel(ctx, id); err == nil {
			deleted++
		}
	}
	d.Catalog.Invalidate(ctx)
	d.Admin.Audit(ctx, adminFromAny(c), "ai.models.delete", "model", "", map[string]any{"count": deleted}, c.ClientIP())
	c.JSON(http.StatusOK, gin.H{"deleted": deleted})
}

// AdminDeleteModel DELETE /api/v1/admin/ai/models/:id
func (d *Deps) AdminDeleteModel(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respond.InvalidArgument(c, "模型 ID 无效")
		return
	}
	if err := d.Store.DeleteModel(c.Request.Context(), id); err != nil {
		respond.Internal(c, "删除失败")
		return
	}
	d.Catalog.Invalidate(c.Request.Context())
	c.Status(http.StatusNoContent)
}

// AdminListAIRequests GET /api/v1/admin/ai/requests
func (d *Deps) AdminListAIRequests(c *gin.Context) {
	ctx := c.Request.Context()
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	filter := postgres.AIRequestFilter{
		Model:  c.Query("model"),
		Query:  c.Query("q"),
		Limit:  limit,
		Cursor: c.Query("cursor"),
	}
	if v := strings.TrimSpace(c.Query("from")); v != "" {
		t, err := time.ParseInLocation("2006-01-02", v, d.Loc)
		if err != nil {
			respond.InvalidArgument(c, "from 日期格式无效，应为 YYYY-MM-DD")
			return
		}
		filter.From = &t
	}
	if v := strings.TrimSpace(c.Query("to")); v != "" {
		t, err := time.ParseInLocation("2006-01-02", v, d.Loc)
		if err != nil {
			respond.InvalidArgument(c, "to 日期格式无效，应为 YYYY-MM-DD")
			return
		}
		filter.To = &t
	}
	if v := strings.TrimSpace(c.Query("device_id")); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			respond.InvalidArgument(c, "device_id 无效")
			return
		}
		filter.DeviceID = &id
	}
	if v := strings.TrimSpace(c.Query("stream")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			respond.InvalidArgument(c, "stream 只能是 true 或 false")
			return
		}
		filter.Stream = &b
	}
	if v := strings.TrimSpace(c.Query("status")); v != "" {
		if v != "ok" && v != "error" {
			respond.InvalidArgument(c, "status 只能是 ok 或 error")
			return
		}
		filter.Status = v
	}
	if v := strings.TrimSpace(c.Query("source")); v != "" {
		if v != model.RequestSourceDevice && v != model.RequestSourcePlayground {
			respond.InvalidArgument(c, "source 只能是 device 或 playground")
			return
		}
		filter.Source = v
	}

	items, nextCursor, hasMore, err := d.Store.ListAIRequests(ctx, filter)
	if err != nil {
		if strings.Contains(err.Error(), "游标无效") {
			respond.InvalidArgument(c, "游标无效")
			return
		}
		respond.Internal(c, "查询 AI 请求日志失败")
		return
	}
	total, _ := d.Store.CountAIRequests(ctx, filter)
	models, _ := d.Store.ListAIRequestModels(ctx, filter.From, filter.To)
	c.JSON(http.StatusOK, gin.H{
		"items":          items,
		"next_cursor":    nextCursor,
		"has_more":       hasMore,
		"total_estimate": total,
		"models":         models,
	})
}

// AdminAIUsage GET /api/v1/admin/ai/usage?from=&to=&group_by=day|device
func (d *Deps) AdminAIUsage(c *gin.Context) {
	ctx := c.Request.Context()
	from, to := d.usageRange(c)
	groupBy := c.DefaultQuery("group_by", "day")
	if groupBy == "device" {
		items, err := d.Store.UsageByDevice(ctx, from, to, 20)
		if err != nil {
			respond.Internal(c, "查询失败")
			return
		}
		c.JSON(http.StatusOK, gin.H{"group_by": "device", "items": items})
		return
	}
	items, err := d.Store.UsageByDay(ctx, from, to)
	if err != nil {
		respond.Internal(c, "查询失败")
		return
	}
	c.JSON(http.StatusOK, gin.H{"group_by": "day", "items": items})
}

func (d *Deps) usageRange(c *gin.Context) (time.Time, time.Time) {
	to := d.Device.Today()
	from := to.AddDate(0, 0, -6)
	if v := c.Query("from"); v != "" {
		if t, err := time.ParseInLocation("2006-01-02", v, d.Loc); err == nil {
			from = t
		}
	}
	if v := c.Query("to"); v != "" {
		if t, err := time.ParseInLocation("2006-01-02", v, d.Loc); err == nil {
			to = t
		}
	}
	return from, to
}

// AdminAuditLogs GET /api/v1/admin/audit
func (d *Deps) AdminAuditLogs(c *gin.Context) {
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "50"))
	items, err := d.Store.ListAudit(c.Request.Context(), limit)
	if err != nil {
		respond.Internal(c, "查询失败")
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}
