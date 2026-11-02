/**
 * Infer data-URL MIME from raw base64 captcha payload.
 * Backend currently returns PNG; older builds may return GIF/JPEG.
 */
export function captchaMimeFromBase64(b64) {
  if (!b64 || typeof b64 !== 'string') return 'image/png'
  const s = b64.replace(/\s+/g, '')
  if (s.startsWith('/9j')) return 'image/jpeg'
  if (s.startsWith('iVBOR')) return 'image/png'
  if (s.startsWith('R0lG')) return 'image/gif'
  if (s.startsWith('UklGR')) return 'image/webp'
  return 'image/png'
}

export function captchaDataUrl(b64) {
  if (!b64) return ''
  return `data:${captchaMimeFromBase64(b64)};base64,${b64}`
}
