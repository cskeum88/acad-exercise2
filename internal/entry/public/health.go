package public

import "context"

// healthPath answers the outside monitoring service (외부 감시, AD-A001).
const healthPath = "/healthz"

// GetHealth says whether the app can serve people now: 200 or 503, and
// nothing about why. The wiring decides it (Healthy) and logs the reason.
func (s *Server) GetHealth(ctx context.Context, _ GetHealthRequestObject) (GetHealthResponseObject, error) {
	if !s.Healthy(ctx) {
		return GetHealth503JSONResponse{Ok: false}, nil
	}
	return GetHealth200JSONResponse{Ok: true}, nil
}
