package handlers

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/guides"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/response"
)

const maxUploadBytes = 20 << 20

var (
	errInvalidPath = errors.New("invalid path")

	allowedUploadExt = map[string]bool{
		".bmp": true, ".gif": true, ".jpg": true, ".jpeg": true, ".png": true,
		".doc": true, ".docx": true, ".xls": true, ".xlsx": true, ".ppt": true, ".pptx": true,
		".txt": true, ".rar": true, ".zip": true, ".gz": true, ".bz2": true,
		".mp4": true, ".avi": true, ".rmvb": true, ".pdf": true,
	}
)

func (s *Server) CommonUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if err := r.ParseMultipartForm(maxUploadBytes); err != nil {
		response.Error(w, "上传失败")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		response.Error(w, "未找到上传文件")
		return
	}
	defer file.Close()

	origBase := sanitizeOriginalName(header.Filename)
	ext := strings.ToLower(filepath.Ext(origBase))
	if !allowedUploadExt[ext] {
		response.Warn(w, "文件类型不合法")
		return
	}
	now := time.Now()
	relative := fmt.Sprintf("upload/%s/%s/%s", now.Format("2006"), now.Format("01"), now.Format("02"))
	dir := filepath.Join(s.Config.UploadPath, relative)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		response.Error(w, "创建上传目录失败")
		return
	}
	filename := strings.ReplaceAll(uuid.NewString(), "-", "") + ext
	target := filepath.Join(dir, filename)
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		response.Error(w, "保存文件失败")
		return
	}
	if _, err := io.Copy(out, file); err != nil {
		_ = out.Close()
		_ = os.Remove(target)
		response.Error(w, "保存文件失败")
		return
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(target)
		response.Error(w, "保存文件失败")
		return
	}
	webPath := fmt.Sprintf("%s/%s/%s", s.Config.UploadPrefix, relative, filename)
	response.SuccessModel(w, "上传成功", map[string]interface{}{
		"fileName": webPath, "newFileName": filename, "originalFilename": origBase,
		"url": joinURL(r, strings.TrimPrefix(webPath, "/")),
	})
}

func (s *Server) CommonGuide(w http.ResponseWriter, r *http.Request) {
	module := strings.TrimPrefix(r.URL.Path, "/common/guide/")
	module = strings.Trim(module, "/")
	guide, err := guides.Load(module)
	if err != nil {
		response.Warn(w, "说明不存在")
		return
	}
	response.Success(w, guide)
}

func (s *Server) CommonDownload(w http.ResponseWriter, r *http.Request) {
	fileName := strings.TrimSpace(r.URL.Query().Get("fileName"))
	realPath, err := resolveSafePath(s.Config.DownloadPath, fileName, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			response.Warn(w, "文件不存在")
			return
		}
		response.Warn(w, "文件名称不合法")
		return
	}
	serveAttachment(w, r, realPath)
}

func (s *Server) CommonDownloadResource(w http.ResponseWriter, r *http.Request) {
	resource := strings.TrimSpace(r.URL.Query().Get("resource"))
	realPath, err := resolveSafePath(s.Config.UploadPath, resource, true)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			response.Warn(w, "文件不存在")
			return
		}
		response.Warn(w, "资源路径不合法")
		return
	}
	serveAttachment(w, r, realPath)
}

func sanitizeOriginalName(name string) string {
	clean := strings.ReplaceAll(name, "\\", "/")
	clean = filepath.Base(clean)
	if clean == "." || clean == "/" || clean == ".." {
		return ""
	}
	return clean
}

func resolveSafePath(baseDir, rawPath string, allowLeadingSlash bool) (string, error) {
	if rawPath == "" || strings.ContainsAny(rawPath, "\x00\r\n\\") {
		return "", errInvalidPath
	}
	relInput := rawPath
	if allowLeadingSlash {
		relInput = strings.TrimLeft(relInput, "/")
	} else if strings.HasPrefix(relInput, "/") || filepath.IsAbs(relInput) {
		return "", errInvalidPath
	}
	if relInput == "" {
		return "", errInvalidPath
	}
	for _, seg := range strings.Split(relInput, "/") {
		if seg == ".." {
			return "", errInvalidPath
		}
	}

	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", errInvalidPath
	}
	realBase, err := filepath.EvalSymlinks(absBase)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", os.ErrNotExist
		}
		return "", errInvalidPath
	}

	candidate := filepath.Join(realBase, relInput)
	absCandidate, err := filepath.Abs(candidate)
	if err != nil {
		return "", errInvalidPath
	}
	if !isWithinBase(realBase, absCandidate) {
		return "", errInvalidPath
	}

	realPath, err := filepath.EvalSymlinks(absCandidate)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", os.ErrNotExist
		}
		return "", errInvalidPath
	}
	if !isWithinBase(realBase, realPath) {
		return "", errInvalidPath
	}
	info, err := os.Stat(realPath)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", errInvalidPath
	}
	return realPath, nil
}

func isWithinBase(baseDir, target string) bool {
	rel, err := filepath.Rel(baseDir, target)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	if strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func serveAttachment(w http.ResponseWriter, r *http.Request, realPath string) {
	disp := mime.FormatMediaType("attachment", map[string]string{
		"filename": filepath.Base(realPath),
	})
	if disp != "" {
		w.Header().Set("Content-Disposition", disp)
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, realPath)
}

// joinURL 生成上传文件的访问地址。
// FIX 2026-11-22 (S13c): 优先使用配置的 PUBLIC_BASE_URL（如 https://sfp.example.com），不再信任客户端可伪造的 Host；
// 未配置时退回原行为，但 X-Forwarded-Proto 仅接受 http/https，Host 做基本字符校验。
func joinURL(r *http.Request, path string) string {
	rel := strings.TrimPrefix(path, "/")
	if base := strings.TrimRight(strings.TrimSpace(os.Getenv("PUBLIC_BASE_URL")), "/"); base != "" {
		return base + "/" + rel
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if fwd := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))); fwd == "http" || fwd == "https" {
		scheme = fwd
	}
	host := r.Host
	if host == "" || strings.ContainsAny(host, "/\\@?#<>\"' ") {
		host = "localhost"
	}
	return fmt.Sprintf("%s://%s/%s", scheme, host, rel)
}
