package interceptor

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	triggersApi "github.com/tektoncd/triggers/pkg/apis/triggers/v1alpha1"
	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	certresources "knative.dev/pkg/webhook/certificates/resources"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	testCertsNamespace = "krci"
	testCertsService   = "edp-service"
	testCertsHost      = "edp-service.krci.svc"
	testInterceptor    = "edp"
)

func newCertsClient(t *testing.T, secretData map[string][]byte) ctrlClient.Client {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, triggersApi.AddToScheme(scheme))

	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&triggersApi.Interceptor{
			ObjectMeta: metav1.ObjectMeta{Namespace: testCertsNamespace, Name: testInterceptor},
			Spec: triggersApi.InterceptorSpec{ClientConfig: triggersApi.ClientConfig{
				Service: &triggersApi.ServiceReference{Name: testCertsService, Namespace: testCertsNamespace},
			}},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: testCertsNamespace, Name: SecretCertsName},
			Data:       secretData,
		},
	).Build()
}

func startInterceptor(t *testing.T, client ctrlClient.Client) (*CertData, *corev1.Secret, *triggersApi.Interceptor) {
	t.Helper()

	service := NewSecretService(client)

	certData, err := service.EnsureCertsSecret(t.Context(), zap.NewNop().Sugar(), testCertsNamespace, testInterceptor)
	require.NoError(t, err)
	require.NoError(t, service.UpdateCABundle(t.Context(), testCertsNamespace, testInterceptor, certData.CaCert))

	secret, registration := &corev1.Secret{}, &triggersApi.Interceptor{}
	require.NoError(t, client.Get(
		t.Context(), ctrlClient.ObjectKey{Namespace: testCertsNamespace, Name: SecretCertsName}, secret))
	require.NoError(t, client.Get(
		t.Context(), ctrlClient.ObjectKey{Namespace: testCertsNamespace, Name: testInterceptor}, registration))

	return certData, secret, registration
}

func TestSecretService_SecondStartKeepsTheCertificate(t *testing.T) {
	t.Parallel()

	client := newCertsClient(t, nil)

	firstCert, firstSecret, firstRegistration := startInterceptor(t, client)
	secondCert, secondSecret, secondRegistration := startInterceptor(t, client)

	require.NoError(t, firstCert.check(testCertsHost, time.Now()))
	assert.Equal(t, firstCert, secondCert)
	assert.Equal(t, firstSecret, secondSecret)
	assert.Equal(t, firstRegistration, secondRegistration)
	assert.Equal(t, firstCert.CaCert, secondRegistration.Spec.ClientConfig.CaBundle)
}

func TestSecretService_StartRestoresTheCABundle(t *testing.T) {
	t.Parallel()

	client := newCertsClient(t, nil)
	cert, _, registration := startInterceptor(t, client)

	registration.Spec.ClientConfig.CaBundle = nil
	require.NoError(t, client.Update(t.Context(), registration))

	_, _, registration = startInterceptor(t, client)

	assert.Equal(t, cert.CaCert, registration.Spec.ClientConfig.CaBundle)
}

func TestSecretService_StartReplacesACertificateThatIsNotUsable(t *testing.T) {
	t.Parallel()

	create := func(t *testing.T, service string, validFor time.Duration) map[string][]byte {
		t.Helper()

		key, cert, ca, err := certresources.CreateCerts(
			t.Context(), service, testCertsNamespace, time.Now().Add(validFor))
		require.NoError(t, err)

		return map[string][]byte{secretServerKey: key, secretServerCert: cert, secretCACert: ca}
	}
	replace := func(t *testing.T, key string) map[string][]byte {
		t.Helper()

		data := create(t, testCertsService, decade)
		data[key] = create(t, testCertsService, decade)[key]

		return data
	}

	for name, data := range map[string]map[string][]byte{
		"no data":                {},
		"text":                   {secretServerKey: []byte("a"), secretServerCert: []byte("b"), secretCACert: []byte("c")},
		"another service":        create(t, "other-service", decade),
		"it ends soon":           create(t, testCertsService, certRenewBefore-time.Hour),
		"it ended":               create(t, testCertsService, -time.Hour),
		"key of another one":     replace(t, secretServerKey),
		"CA of another one":      replace(t, secretCACert),
		"server cert of another": replace(t, secretServerCert),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cert, secret, registration := startInterceptor(t, newCertsClient(t, data))

			require.NoError(t, cert.check(testCertsHost, time.Now()))
			assert.Equal(t, map[string][]byte{
				secretServerKey: cert.ServerKey, secretServerCert: cert.ServerCert, secretCACert: cert.CaCert,
			}, secret.Data)
			assert.NotEqual(t, data[secretServerCert], cert.ServerCert)
			assert.Equal(t, cert.CaCert, registration.Spec.ClientConfig.CaBundle)
		})
	}
}

func TestCertData_CheckWithoutACA(t *testing.T) {
	t.Parallel()

	key, cert, _, err := certresources.CreateCerts(
		t.Context(), testCertsService, testCertsNamespace, time.Now().Add(decade))
	require.NoError(t, err)

	assert.EqualError(t,
		NewCertData(key, cert, nil).check(testCertsHost, time.Now()),
		"no CA certificate")
}
