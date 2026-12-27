use rustls::client::danger::{HandshakeSignatureValid, ServerCertVerified, ServerCertVerifier};
use rustls::pki_types::{CertificateDer, ServerName, UnixTime};
use rustls::{ClientConfig, DigitallySignedStruct, Error as TlsError, SignatureScheme};
use sha2::{Digest, Sha256};
use std::sync::Arc;

pub fn derive_sas(hub_fingerprint_hex: &str, device_id: &str) -> String {
    let mut hasher = Sha256::new();
    hasher.update(format!("{}|{}", hub_fingerprint_hex.to_lowercase(), device_id));
    let h = hasher.finalize();
    let val = (((h[0] as u32) << 16) | ((h[1] as u32) << 8) | (h[2] as u32)) % 1_000_000;
    format!("{:06}", val)
}

#[derive(Debug)]
struct PinnedFingerprintVerifier {
    expected_sha256_hex: Option<String>,
    provider: Arc<rustls::crypto::CryptoProvider>,
}

impl ServerCertVerifier for PinnedFingerprintVerifier {
    fn verify_server_cert(
        &self,
        end_entity: &CertificateDer<'_>,
        _intermediates: &[CertificateDer<'_>],
        _server_name: &ServerName<'_>,
        _ocsp_response: &[u8],
        _now: UnixTime,
    ) -> Result<ServerCertVerified, TlsError> {
        let actual_hex = hex::encode(Sha256::digest(end_entity.as_ref()));
        if let Some(expected) = &self.expected_sha256_hex {
            let norm = expected.replace(':', "").to_lowercase();
            if !norm.is_empty() && actual_hex != norm {
                return Err(TlsError::General(format!(
                    "Hub TLS certificate fingerprint mismatch! expected={} actual={}",
                    norm, actual_hex
                )));
            }
        }
        Ok(ServerCertVerified::assertion())
    }

    fn verify_tls12_signature(
        &self,
        message: &[u8],
        cert: &CertificateDer<'_>,
        dss: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, TlsError> {
        rustls::crypto::verify_tls12_signature(
            message,
            cert,
            dss,
            &self.provider.signature_verification_algorithms,
        )
    }

    fn verify_tls13_signature(
        &self,
        message: &[u8],
        cert: &CertificateDer<'_>,
        dss: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, TlsError> {
        rustls::crypto::verify_tls13_signature(
            message,
            cert,
            dss,
            &self.provider.signature_verification_algorithms,
        )
    }

    fn supported_verify_schemes(&self) -> Vec<SignatureScheme> {
        self.provider
            .signature_verification_algorithms
            .supported_schemes()
    }
}

pub fn build_rustls_client_config(pinned_fingerprint_hex: Option<String>) -> ClientConfig {
    let provider = Arc::new(rustls::crypto::ring::default_provider());
    let verifier = Arc::new(PinnedFingerprintVerifier {
        expected_sha256_hex: pinned_fingerprint_hex,
        provider: provider.clone(),
    });
    ClientConfig::builder_with_provider(provider)
        .with_safe_default_protocol_versions()
        .expect("rustls protocol versions")
        .dangerous()
        .with_custom_certificate_verifier(verifier)
        .with_no_client_auth()
}

pub fn build_http_client(pinned_fingerprint_hex: Option<String>) -> reqwest::Result<reqwest::Client> {
    let cfg = build_rustls_client_config(pinned_fingerprint_hex);
    reqwest::Client::builder()
        .no_proxy()
        .redirect(reqwest::redirect::Policy::none())
        .use_preconfigured_tls(cfg)
        .timeout(std::time::Duration::from_secs(30))
        .build()
}

pub fn build_ws_connector(pinned_fingerprint_hex: Option<String>) -> tokio_tungstenite::Connector {
    tokio_tungstenite::Connector::Rustls(Arc::new(build_rustls_client_config(pinned_fingerprint_hex)))
}
