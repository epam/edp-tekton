package interceptor

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"
	clientinterceptor "sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestNewTimeout(t *testing.T) {
	for value, want := range map[string]struct {
		timeout time.Duration
		errors  int
	}{
		"":      {timeout: DefaultTimeout},
		"5s":    {timeout: 5 * time.Second},
		"15s":   {timeout: MaxTimeout},
		"20s":   {timeout: MaxTimeout, errors: 1},
		"3s":    {timeout: minTimeout},
		"500ms": {timeout: minTimeout, errors: 1},
		"-1s":   {timeout: minTimeout, errors: 1},
		"eight": {timeout: DefaultTimeout, errors: 1},
	} {
		t.Run(value, func(t *testing.T) {
			t.Setenv(timeoutEnv, value)

			core, logs := observer.New(zapcore.ErrorLevel)

			assert.Equal(t, want.timeout, newTimeout(zap.New(core).Sugar()))
			assert.Equal(t, want.errors, logs.Len())
		})
	}
}

func TestDefaultTimeout_CoversTheLimitsOfTheSteps(t *testing.T) {
	t.Parallel()

	const eventListenerLimit = 10 * time.Second

	assert.Greater(t, DefaultTimeout, serviceAccountsTimeout+cancelInProgressTimeout+queuedStatusPostTimeout)
	assert.Less(t, DefaultTimeout, eventListenerLimit)
	assert.Greater(t, minTimeout, serviceAccountsTimeout)
}

func TestEDPInterceptor_Execute_HasTheTimeoutOfTheEnvironment(t *testing.T) {
	t.Setenv(timeoutEnv, "5s")

	var left time.Duration

	i, _ := newServiceAccountInterceptor(t,
		clientinterceptor.Funcs{
			List: func(
				ctx context.Context, c ctrlClient.WithWatch, list ctrlClient.ObjectList, opts ...ctrlClient.ListOption,
			) error {
				deadline, _ := ctx.Deadline()
				left = time.Until(deadline)

				return c.List(ctx, list, opts...)
			},
		},
		branchWithPipelines(),
	)

	assert.True(t, executeGitLabEvent(t, i, nil).Continue)
	assert.Greater(t, left, 4*time.Second)
	assert.LessOrEqual(t, left, 5*time.Second)
}
