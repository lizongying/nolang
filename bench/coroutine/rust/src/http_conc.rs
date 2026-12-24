use std::time::Instant;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpStream;

const WORKERS: usize = 4;
const REQS: usize = 150;
const ADDR: &str = "127.0.0.1:18912";

async fn one() -> bool {
    let mut s = match TcpStream::connect(ADDR).await {
        Ok(s) => s,
        Err(_) => return false,
    };
    let req = b"GET / HTTP/1.1\r\nHost: 127.0.0.1:18912\r\nConnection: close\r\n\r\n";
    if s.write_all(req).await.is_err() {
        return false;
    }
    let mut buf = Vec::with_capacity(256);
    let _ = s.read_to_end(&mut buf).await;
    buf.starts_with(b"HTTP/1.1 200")
}

#[tokio::main(flavor = "current_thread")]
async fn main() {
    let t0 = Instant::now();
    let mut handles = Vec::with_capacity(WORKERS);
    for _ in 0..WORKERS {
        handles.push(tokio::spawn(async {
            let mut ok = 0usize;
            for _ in 0..REQS {
                if one().await {
                    ok += 1;
                }
            }
            ok
        }));
    }
    let mut total = 0usize;
    for h in handles {
        total += h.await.unwrap();
    }
    println!("rust-http ok={} ms={}", total, t0.elapsed().as_millis());
}
