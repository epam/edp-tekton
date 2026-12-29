package interceptor

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"time"

	triggersApi "github.com/tektoncd/triggers/pkg/apis/triggers/v1alpha1"
	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	certresources "knative.dev/pkg/webhook/certificates/resources"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	// SecretCertsName is name of secret where ca-cert, server-cert, server-key will be stored after generation.
	SecretCertsName = "tekton-edp-interceptor-certs"
	// secretServerKey is the name of the key associated with the secret's private key.
	secretServerKey = "server-key.pem"
	// SecretServerCert is the name of the key associated with the secret's public key.
	secretServerCert = "server-cert.pem"
	// SecretCACert is the name of the key associated with the certificate of the CA for the keypair.
	secretCACert    = "ca-cert.pem"
	decade          = 100 * 365 * 24 * time.Hour
	certRenewBefore = 30 * 24 * time.Hour
)

type CertData struct {
	ServerKey  []byte
	ServerCert []byte
	CaCert     []byte
}

func NewCertData(serverKey, serverCert, caCert []byte) *CertData {
	return &CertData{ServerKey: serverKey, ServerCert: serverCert, CaCert: caCert}
}

// An EventListener trusts only CaCert and connects to the service host.
func (d *CertData) check(host string, now time.Time) error {
	pair, err := tls.X509KeyPair(d.ServerCert, d.ServerKey)
	if err != nil {
		return fmt.Errorf("failed to load the certificate and its key: %w", err)
	}

	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(d.CaCert) {
		return errors.New("no CA certificate")
	}

	for _, at := range []time.Time{now, now.Add(certRenewBefore)} {
		if _, err := pair.Leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: roots, CurrentTime: at}); err != nil {
			return fmt.Errorf("failed to verify the certificate for %s: %w", at.Format(time.DateOnly), err)
		}
	}

	return nil
}

type SecretService struct {
	client ctrlClient.Client
}

func NewSecretService(client ctrlClient.Client) *SecretService {
	return &SecretService{client: client}
}

// EnsureCertsSecret keeps a usable certificate: an EventListener reads a new CA only once a minute, and until
// then each event fails.
func (s *SecretService) EnsureCertsSecret(
	ctx context.Context,
	log *zap.SugaredLogger,
	namespace,
	interceptorName string,
) (*CertData, error) {
	interceptor := &triggersApi.Interceptor{}

	err := s.client.Get(ctx, ctrlClient.ObjectKey{Namespace: namespace, Name: interceptorName}, interceptor)
	if err != nil {
		return nil, fmt.Errorf("failed to get Interceptor: %w", err)
	}

	service := interceptor.Spec.ClientConfig.Service
	host := fmt.Sprintf("%s.%s.svc", service.Name, service.Namespace)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: SecretCertsName}}

	var certData *CertData

	result, err := controllerutil.CreateOrUpdate(ctx, s.client, secret, func() error {
		certData = NewCertData(secret.Data[secretServerKey], secret.Data[secretServerCert], secret.Data[secretCACert])

		checkErr := certData.check(host, time.Now())
		if checkErr == nil {
			return nil
		}

		log.Infof("Creating a new certificate, the secret %s has no usable one: %s", SecretCertsName, checkErr)

		serverKey, serverCert, caCert, err := certresources.CreateCerts(
			ctx, service.Name, service.Namespace, time.Now().Add(decade),
		)
		if err != nil {
			return fmt.Errorf("failed to create certs: %w", err)
		}

		certData = NewCertData(serverKey, serverCert, caCert)
		secret.Data = map[string][]byte{
			secretServerKey:  serverKey,
			secretServerCert: serverCert,
			secretCACert:     caCert,
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create or update secret %s: %w", SecretCertsName, err)
	}

	log.Infof("Certificate of the secret %s: %s", SecretCertsName, result)

	return certData, nil
}

// UpdateCABundle updates Interceptor CaBundle spec with CA certificate.
func (s *SecretService) UpdateCABundle(
	ctx context.Context,
	namespace,
	interceptorName string,
	ca []byte,
) error {
	interceptor := &triggersApi.Interceptor{}

	err := s.client.Get(ctx, ctrlClient.ObjectKey{Namespace: namespace, Name: interceptorName}, interceptor)
	if err != nil {
		return fmt.Errorf("failed to get Interceptor: %w", err)
	}

	if bytes.Equal(interceptor.Spec.ClientConfig.CaBundle, ca) {
		return nil
	}

	interceptor.Spec.ClientConfig.CaBundle = ca

	if err = s.client.Update(ctx, interceptor); err != nil {
		return fmt.Errorf("failed to update Interceptor caBundle: %w", err)
	}

	return nil
}
