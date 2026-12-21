package exportjob

import "fmt"

// readyHTML is the "your file is ready" email body. Dependency-free inline HTML (same approach as the
// OTP template) so it renders in any mail client. title is the producer's artifact title; url is the
// presigned download link (valid for DownloadTTL).
func readyHTML(title, url string) string {
	return fmt.Sprintf(`<!doctype html>
<html>
  <body style="margin:0;padding:0;background:#f6f7f9;font-family:-apple-system,Segoe UI,Roboto,Helvetica,Arial,sans-serif;">
    <table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:#f6f7f9;padding:32px 0;">
      <tr><td align="center">
        <table role="presentation" width="440" cellpadding="0" cellspacing="0" style="background:#ffffff;border-radius:12px;padding:32px;max-width:440px;">
          <tr><td style="font-size:18px;font-weight:600;color:#111827;padding-bottom:8px;">Your %s is ready</td></tr>
          <tr><td style="font-size:14px;color:#6b7280;line-height:20px;padding-bottom:24px;">We've generated your file. The link stays valid for 7 days.</td></tr>
          <tr><td align="center" style="padding:8px 0 24px;">
            <a href="%s" style="display:inline-block;background:#1e3a8a;color:#ffffff;text-decoration:none;font-size:15px;font-weight:600;border-radius:10px;padding:12px 24px;">Download</a>
          </td></tr>
          <tr><td style="font-size:12px;color:#9ca3af;line-height:18px;">If the button doesn't work, copy this link into your browser:<br>%s</td></tr>
        </table>
      </td></tr>
    </table>
  </body>
</html>`, title, url, url)
}
