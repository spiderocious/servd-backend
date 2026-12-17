package lead

import (
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
)

// controller is thin (RFC §2d-bis): parse + validate the request, call the service, and hand
// the result to ResponseUtil. *gin.Context stops HERE — it never reaches the service.
type controller struct {
	svc Service
	ru  *httpx.ResponseUtil
}

func newController(svc Service, ru *httpx.ResponseUtil) *controller {
	return &controller{svc: svc, ru: ru}
}

// create handles POST /demo-requests.
func (ct *controller) create(c *gin.Context) {
	var in CreateDemoRequestInput
	// Malformed JSON is a client 400 (SV-REQ-ERR-0001), never a 500 (RFC §4a-env, §12f.iii).
	if err := c.ShouldBindJSON(&in); err != nil {
		ct.ru.Fail(c, httpx.NewFailure(codes.ReqMalformed).WithDiagnostic(err.Error()))
		return
	}
	res := ct.svc.Create(c.Request.Context(), in)
	httpx.Result(ct.ru, c, res)
}

// availability handles GET /demo-requests/availability?date=YYYY-MM-DD, returning the hourly
// slots still open on that date so the popup shows only unbooked times.
func (ct *controller) availability(c *gin.Context) {
	res := ct.svc.Availability(c.Request.Context(), c.Query("date"))
	httpx.Result(ct.ru, c, res)
}
