package sessionflow

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"path"
	"strings"
)

// Keep binary bytes only once, in the original session's user message. Indexes
// and public metadata never grant a caller access to another session or path.
type imageRef struct {
	ID, Name, MIME, SHA              string
	Bytes, Width, Height, Msg, Block int
}
type imageUpload struct {
	Ref  imageRef
	Data string
}

func (r imageRef) public() M {
	return M{"file_id": r.ID, "name": r.Name, "path": "inputs/" + r.ID + "/" + r.Name, "mime_type": r.MIME, "bytes": r.Bytes, "width": r.Width, "height": r.Height, "sha256": r.SHA, "sent_to_model": true}
}
func visionCap(m M) bool {
	switch a := m["input"].(type) {
	case []any:
		for _, x := range a {
			if x == "image" {
				return true
			}
		}
	case []string:
		for _, x := range a {
			if x == "image" {
				return true
			}
		}
	}
	return false
}

type visionConflict struct {
	model   string
	choices []M
}

func (e *visionConflict) Error() string {
	return "所选模型不接受图片。请选择支持视觉的模型。"
}

func (v *Server) imageTurn(r record, text string) (any, error) {
	if len(r.pendingImages) == 0 {
		return text, nil
	}
	cfg := v.desktop
	if cfg == nil || (!r.forceImages && !visionCap(cfg.profile.selected())) {
		var choices = []M{}
		if cfg != nil {
			for _, m := range cfg.profile.Models {
				if visionCap(m) {
					choices = append(choices, M{"id": m["id"], "name": m["name"], "input": m["input"]})
				}
			}
		}
		return nil, &visionConflict{r.Model, choices}
	}
	content := []any{}
	if text != "" {
		content = append(content, M{"type": "text", "text": text})
	}
	refs := []imageRef{}
	size := 0
	for _, u := range r.pendingImages {
		ref := u.Ref
		ref.Block = len(content)
		refs = append(refs, ref)
		content = append(content, M{"type": "image", "mimeType": ref.MIME, "data": u.Data})
		size += len(u.Data)
	}
	raw, e := json.Marshal(r)
	if e != nil || len(raw)+size+128*1024 > maxSessionBytes {
		return nil, bad(413, "会话附件存储已满，请新建会话")
	}
	msg := M{"role": "user", "content": content, "af_local_images": refs}
	if r.forceImages {
		msg["force_vision"] = true
	}
	return msg, nil
}
func uploads(v any) ([]imageUpload, error) {
	if v == nil {
		return nil, nil
	}
	a, ok := v.([]any)
	if !ok || len(a) > 4 {
		return nil, bad(400, "每次最多接受四张 PNG/JPEG 图片")
	}
	total := 0
	out := []imageUpload{}
	for _, x := range a {
		m := o(x)
		if e := checkedKeys(m, "name", "mime_type", "data_base64"); e != nil {
			return nil, e
		}
		raw := s(m["data_base64"])
		if len(raw) > base64.StdEncoding.EncodedLen(4<<20) {
			return nil, bad(413, "单图超过 4 MiB")
		}
		b, e := base64.StdEncoding.Strict().DecodeString(raw)
		if e != nil || len(b) == 0 || base64.StdEncoding.EncodeToString(b) != raw {
			return nil, bad(400, "图片数据无效")
		}
		total += len(b)
		if len(b) > 4<<20 || total > 6<<20 {
			return nil, bad(413, "图片总量超过限制")
		}
		cfg, kind, e := image.DecodeConfig(bytes.NewReader(b))
		if e != nil || kind != "png" && kind != "jpeg" {
			return nil, bad(400, "图片格式无效")
		}
		if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 8192 || cfg.Height > 8192 || int64(cfg.Width)*int64(cfg.Height) > 25000000 {
			return nil, bad(413, "图片像素数超过限制")
		}
		typ := "image/" + kind
		decl := strings.ToLower(s(m["mime_type"]))
		if decl != "" && decl != typ && !(kind == "jpeg" && decl == "image/jpg") {
			return nil, bad(400, "图片声明类型与内容不一致")
		}
		name := strings.TrimSpace(s(m["name"]))
		if name == "" {
			name = fmt.Sprintf("image-%d.%s", len(out)+1, kind)
		}
		if len(name) > 180 || strings.ContainsAny(name, "/\\:*?\"<>|") || invalidInputName.MatchString(name) || path.Base(name) != name || name == "." || name == ".." {
			return nil, bad(400, "图片名称无效")
		}
		out = append(out, imageUpload{imageRef{ID: id("image-"), Name: name, MIME: typ, SHA: fmt.Sprintf("%x", sha256.Sum256(b)), Bytes: len(b), Width: cfg.Width, Height: cfg.Height}, raw})
	}
	return out, nil
}
func findImage(r record, id string) (imageRef, bool) {
	for _, im := range r.ImageRefs {
		if im.ID == id {
			return im, true
		}
	}
	return imageRef{}, false
}
func imageBytes(r record, im imageRef) ([]byte, bool) {
	if im.Msg < 0 || im.Msg >= len(r.History) {
		return nil, false
	}
	b, _ := r.History[im.Msg]["content"].([]any)
	if im.Block < 0 || im.Block >= len(b) {
		return nil, false
	}
	block := o(b[im.Block])
	if block["type"] != "image" || block["mimeType"] != im.MIME {
		return nil, false
	}
	raw, e := base64.StdEncoding.DecodeString(s(block["data"]))
	return raw, e == nil && len(raw) == im.Bytes && fmt.Sprintf("%x", sha256.Sum256(raw)) == im.SHA
}

func uploadRequest(b M) ([]imageUpload, bool, error) {
	switch b["image_policy"] {
	case nil, "", "require_vision":
		ims, err := uploads(b["images"])
		return ims, false, err
	case "force_images":
		ims, err := uploads(b["images"])
		return ims, true, err
	case "strip_images":
		return nil, false, nil
	default:
		return nil, false, bad(400, "图片策略无效")
	}
}
