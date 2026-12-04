package handlers

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/response"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

const maxAvatarBytes = 5 << 20

var allowedAvatarMIMEs = map[string]string{
	"image/png":  ".png",
	"image/jpeg": ".jpg",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

var allowedProfileStaticTypes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".bmp":  "image/bmp",
	".webp": "image/webp",
	".ico":  "image/x-icon",
}

func (s *Server) ProfileGet(w http.ResponseWriter, r *http.Request) {
	op := auth.UserFrom(r.Context())
	if op == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return
	}
	userMap, roleGroup, postGroup, err := s.DB.GetUserProfileDetail(r.Context(), op.UserID)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	if userMap == nil {
		response.Warn(w, "用户不存在")
		return
	}
	response.SuccessModel(w, "操作成功", map[string]interface{}{
		"data":      userMap,
		"roleGroup": roleGroup,
		"postGroup": postGroup,
	})
}

func (s *Server) ProfileUpdate(w http.ResponseWriter, r *http.Request) {
	op := auth.UserFrom(r.Context())
	if op == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return
	}
	var body struct {
		NickName    string `json:"nickName"`
		Phonenumber string `json:"phonenumber"`
		Email       string `json:"email"`
		Sex         string `json:"sex"`
	}
	if err := parseJSON(r, &body); err != nil {
		response.Error(w, "参数错误")
		return
	}
	nickName := strings.TrimSpace(body.NickName)
	phone := strings.TrimSpace(body.Phonenumber)
	email := strings.TrimSpace(body.Email)
	sex := strings.TrimSpace(body.Sex)
	if nickName == "" || utf8.RuneCountInString(nickName) > 30 {
		response.Warn(w, "用户昵称不能为空且长度不能超过30个字符")
		return
	}
	if len(phone) > 20 || len(email) > 50 {
		response.Warn(w, "联系方式格式不合法")
		return
	}
	if sex != "" && sex != "0" && sex != "1" && sex != "2" {
		response.Warn(w, "性别参数不合法")
		return
	}
	if err := s.DB.UpdateUserProfile(r.Context(), op.UserID, nickName, phone, email, sex, op.UserName); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	s.Auth.InvalidateUser(r.Context(), op.UserID)
	response.SuccessMsg(w, "修改成功")
}

func (s *Server) ProfileUpdatePwd(w http.ResponseWriter, r *http.Request) {
	op := auth.UserFrom(r.Context())
	if op == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return
	}
	var body struct {
		OldPassword string `json:"oldPassword"`
		NewPassword string `json:"newPassword"`
	}
	if err := parseJSON(r, &body); err != nil {
		response.Error(w, "参数错误")
		return
	}
	if body.OldPassword == "" || body.NewPassword == "" {
		response.Warn(w, "旧密码与新密码不能为空")
		return
	}
	userName, currentHash, err := s.DB.GetUserPasswordHash(r.Context(), op.UserID)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	if currentHash == "" {
		response.Warn(w, "用户不存在")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(currentHash), []byte(body.OldPassword)); err != nil {
		response.Warn(w, "修改密码失败，旧密码错误")
		return
	}
	if body.NewPassword == body.OldPassword {
		response.Warn(w, "新密码不能与旧密码相同")
		return
	}
	if err := validatePassword(userName, body.NewPassword); err != nil {
		response.Warn(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	newHash, err := auth.HashPassword(body.NewPassword)
	if err != nil {
		response.Error(w, "密码加密失败")
		return
	}
	if err := s.DB.ResetUserPassword(r.Context(), op.UserID, newHash, op.UserName); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	s.Auth.RevokeUserSessions(r.Context(), op.UserID)
	response.SuccessMsg(w, "修改成功")
}

func (s *Server) ProfileAvatar(w http.ResponseWriter, r *http.Request) {
	op := auth.UserFrom(r.Context())
	if op == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAvatarBytes)
	if err := r.ParseMultipartForm(maxAvatarBytes); err != nil {
		response.Warn(w, "头像大小不能超过5MB")
		return
	}
	file, header, err := r.FormFile("avatarfile")
	if err != nil {
		file, header, err = r.FormFile("file")
	}
	if err != nil {
		response.Warn(w, "未找到上传头像文件")
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxAvatarBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxAvatarBytes {
		response.Warn(w, "头像文件无效或超出大小限制")
		return
	}
	detectedMIME := http.DetectContentType(data)
	canonicalExt, ok := allowedAvatarMIMEs[detectedMIME]
	if !ok {
		response.Warn(w, "仅支持 PNG/JPG/GIF/WEBP 格式头像图片")
		return
	}
	if origBase := sanitizeOriginalName(header.Filename); origBase != "" {
		if origExt := strings.ToLower(filepath.Ext(origBase)); origExt != "" {
			if _, extOK := allowedProfileStaticTypes[origExt]; !extOK {
				response.Warn(w, "头像文件后缀不合法")
				return
			}
		}
	}

	now := time.Now()
	relative := fmt.Sprintf("avatar/%s/%s/%s", now.Format("2006"), now.Format("01"), now.Format("02"))
	dir := filepath.Join(s.Config.UploadPath, relative)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		response.Error(w, "创建头像目录失败")
		return
	}
	filename := strings.ReplaceAll(uuid.NewString(), "-", "") + canonicalExt
	target := filepath.Join(dir, filename)
	if err := os.WriteFile(target, data, 0o644); err != nil {
		response.Error(w, "保存头像文件失败")
		return
	}
	prefix := strings.TrimRight(s.Config.UploadPrefix, "/")
	if prefix == "" {
		prefix = "/profile"
	}
	webPath := fmt.Sprintf("%s/%s/%s", prefix, relative, filename)
	if err := s.DB.UpdateUserAvatar(r.Context(), op.UserID, webPath, op.UserName); err != nil {
		_ = os.Remove(target)
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	s.Auth.InvalidateUser(r.Context(), op.UserID)
	response.SuccessModel(w, "操作成功", map[string]interface{}{"imgUrl": webPath})
}

func (s *Server) ProfileStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(w, r)
		return
	}
	prefix := strings.TrimSuffix(s.Config.UploadPrefix, "/") + "/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.NotFound(w, r)
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, prefix)
	realPath, err := resolveSafePath(s.Config.UploadPath, rel, true)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ext := strings.ToLower(filepath.Ext(realPath))
	ct, ok := allowedProfileStaticTypes[ext]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	http.ServeFile(w, r, realPath)
}
