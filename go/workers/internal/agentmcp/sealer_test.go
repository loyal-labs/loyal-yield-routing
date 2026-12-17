package agentmcp

import (
	"crypto/sha256"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/jwt"
)

type testHS256Sealer struct {
	signer *jwt.HS256
}

func newTestTokenSealer(secret []byte) AccessTokenSealer {
	sum := sha256.Sum256(secret)
	return testHS256Sealer{signer: jwt.NewHS256(sum[:])}
}

func (t testHS256Sealer) Seal(payload []byte) string {
	return t.signer.SealHS256(payload)
}

func (t testHS256Sealer) Verify(raw, audience string, now time.Time) ([]byte, error) {
	return t.signer.Keys().Verify(raw, jwt.Audience(audience), now)
}
