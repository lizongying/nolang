use std::sync::Arc;
use std::time::Instant;

use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpStream;
use tokio_rustls::rustls;
use tokio_rustls::TlsConnector;

#[derive(Debug)]
struct NoVerify;

impl rustls::client::danger::ServerCertVerifier for NoVerify {
    fn verify_server_cert(
        &self,
        _end_entity: &rustls::pki_types::CertificateDer<'_>,
        _intermediates: &[rustls::pki_types::CertificateDer<'_>],
        _server_name: &rustls::pki_types::ServerName<'_>,
        _ocsp_response: &[u8],
        _now: rustls::pki_types::UnixTime,
    ) -> Result<rustls::client::danger::ServerCertVerified, rustls::Error> {
        Ok(rustls::client::danger::ServerCertVerified::assertion())
    }

    fn verify_tls12_signature(
        &self,
        _message: &[u8],
        _cert: &rustls::pki_types::CertificateDer<'_>,
        _dss: &rustls::DigitallySignedStruct,
    ) -> Result<rustls::client::danger::HandshakeSignatureValid, rustls::Error> {
        Ok(rustls::client::danger::HandshakeSignatureValid::assertion())
    }

    fn verify_tls13_signature(
        &self,
        _message: &[u8],
        _cert: &rustls::pki_types::CertificateDer<'_>,
        _dss: &rustls::DigitallySignedStruct,
    ) -> Result<rustls::client::danger::HandshakeSignatureValid, rustls::Error> {
        Ok(rustls::client::danger::HandshakeSignatureValid::assertion())
    }

    fn supported_verify_schemes(&self) -> Vec<rustls::SignatureScheme> {
        rustls::crypto::ring::default_provider()
            .signature_verification_algorithms
            .supported_schemes()
    }
}

async fn one(addr: &str, host: &str) -> bool {
    let tcp = match TcpStream::connect(addr).await {
        Ok(s) => s,
        Err(e) => {
            if std::env::var("RUST_TLS_DEBUG").is_ok() { eprintln!("tcp: {e}"); }
            return false;
        }
    };
    let mut cfg = rustls::ClientConfig::builder()
        .dangerous()
        .with_custom_certificate_verifier(Arc::new(NoVerify))
        .with_no_client_auth();
    cfg.enable_sni = false;
    let connector = TlsConnector::from(Arc::new(cfg));
    let name = match rustls::pki_types::ServerName::try_from(host.to_string()) {
        Ok(n) => n,
        Err(_) => return false,
    };
    let mut tls = match connector.connect(name, tcp).await {
        Ok(t) => t,
        Err(e) => {
            if std::env::var("RUST_TLS_DEBUG").is_ok() { eprintln!("tls: {e}"); }
            return false;
        }
    };
    let req = format!(
        "GET / HTTP/1.1\r\nHost: {host}\r\nConnection: close\r\nUser-Agent: rust-https/1.0\r\n\r\n"
    );
    if let Err(e) = tls.write_all(req.as_bytes()).await {
        if std::env::var("RUST_TLS_DEBUG").is_ok() { eprintln!("write: {e}"); }
        return false;
    }
    let mut buf = Vec::with_capacity(4096);
    if let Err(e) = tls.read_to_end(&mut buf).await {
        // Python's ssl server closes without TLS close_notify; any bytes we did
        // receive are a complete HTTP/1.1 response (Content-Length: 2).
        if buf.is_empty() {
            if std::env::var("RUST_TLS_DEBUG").is_ok() { eprintln!("read: {e} len=0"); }
            return false;
        }
    }
    let ok = buf.starts_with(b"HTTP/1.1 200") || buf.starts_with(b"HTTP/1.0 200");
    if !ok && std::env::var("RUST_TLS_DEBUG").is_ok() {
        eprintln!("bad response len={} head={:?}", buf.len(), String::from_utf8_lossy(&buf[..buf.len().min(16)]));
    }
    ok
}

#[tokio::main(flavor = "current_thread")]
async fn main() {
    const WORKERS: usize = 4;
    const REQS: usize = 150;
    let addr = "127.0.0.1:18915";
    let host = "127.0.0.1";

    let t0 = Instant::now();
    let mut handles = Vec::new();
    for _ in 0..WORKERS {
        handles.push(tokio::spawn(async move {
            let mut ok = 0usize;
            for _ in 0..REQS {
                if one(addr, host).await {
                    ok += 1;
                }
            }
            ok
        }));
    }
    let mut ok = 0usize;
    for h in handles {
        ok += h.await.unwrap_or(0);
    }
    println!(
        "rust-https ok={} ms={}",
        ok,
        t0.elapsed().as_millis()
    );
}
