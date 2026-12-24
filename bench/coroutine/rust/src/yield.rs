use std::time::Instant;

const N_TASKS: usize = 50;
const N_YIELD: usize = 2000;

#[tokio::main(flavor = "current_thread")]
async fn main() {
    let t0 = Instant::now();
    let mut handles = Vec::with_capacity(N_TASKS);
    for _ in 0..N_TASKS {
        handles.push(tokio::spawn(async {
            for _ in 0..N_YIELD {
                tokio::task::yield_now().await;
            }
        }));
    }
    for h in handles {
        h.await.unwrap();
    }
    println!("rust-yield us={}", t0.elapsed().as_micros());
}
