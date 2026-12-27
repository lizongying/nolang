---
sidebar_position: 4.5
---

## 스레드 동기화(Sync)

`std/sync`는 `th` OS 스레드 간에 공유하는 메모리용 동기화 프리미티브를 제공합니다:
뮤텍스(`mutex`), 조건 변수(`cond`), 읽기/쓰기 락(`rwlock`), 카운팅 세마포어(`semaphore`),
일회성 초기화 래치(`once`).

모든 상태는 힙에 있는 `atomic.word`([원자적 연산](atomic) 참조)에 저장되며, 구조체 자체는
`[]i64` 수명 앵커와 `i64` 주소만 담습니다. `th` 인자 전달이나 `th { ... }` 캡처 시 구조체는
값 복사되지만 주소는 그대로라서, 모든 스레드가 같은 동기화 상태에 접근합니다.

> **`pr` 자식 프로세스와 함께 사용하지 마세요**: `fork` 후에는 호출한 스레드만 남으므로
> 락 상태가 일관되지 않습니다.
>
> **`co` 코루틴 안에서 이 락들을 경쟁하지 마세요**: `co`는 단일 스레드 협력 스케줄링이라
> 대기 측이 스핀하면 스케줄러가 막힙니다. 코루틴 간 협력에는 `chan[T]`를 사용하세요.

### 빠른 예제

```no
# std/sync
# std/atomic

m = sync.new-mutex()
counter = atomic.new(0)

bump = (m sync.mutex, c atomic.word, n i64) {
    i <- [0..n): {
        m.lock()
        v = atomic.load(c)
        nv = v + 1: {
            ok -> it

            -> v
        }
        atomic.store(c, nv)
        m.unlock()
    }
}

awy {
    8 * {
        th bump(m, counter, 1000)
    }
}
print(atomic.load(counter))   ; => 8000
```

### mutex — 뮤텍스

재진입 불가 뮤텍스로 한 번에 하나의 스레드만 보유할 수 있습니다. 소유권은 검사하지 않으며
보유한 스레드가 직접 해제합니다.

```no
m = sync.new-mutex()
ok = m.try-lock()    ; 대기 없이 획득 시도; true=성공, false=이미 점유됨
m.lock()             ; 획득할 때까지 블록
m.unlock()           ; 해제
```

`lock`은 상태를 읽기 전용으로 확인한 뒤 CAS(test-and-test-and-set)를 수행하고, 실패하면
짧게 바쁜 대기를 한 뒤 지수 백오프로 잠듭니다.

### cond — 조건 변수

`mutex`와 함께 사용합니다(Mesa 의미론: 조건식은 호출자가 루프에서 다시 검사해야 합니다).

```no
c = sync.new-cond()

m.lock()
(ready == false) {
    c.wait(m)        ; m을 해제하고 대기; 반환 전에 m을 다시 획득
}
; ready 소비 ...
m.unlock()

c.signal()           ; 가장 이른 대기자 하나를 깨움
c.broadcast()        ; 현재 대기자 전부를 깨움
```

- `cond.wait(m)`은 먼저 대기 티켓을 받고, `m`을 해제해 티켓이 허용될 때까지 기다린 뒤,
  마지막으로 `m`을 다시 획득하고 반환합니다.
- `cond.signal()`은 가장 이른 미허용 티켓 하나만 허용(대기자 하나만 깨움);
  `cond.broadcast()`는 받은 티켓 전부를 허용합니다.
- `signal` / `broadcast`는 같은 `mutex`를 보유한 상태에서 호출해 `wait`의 티켓 받기와
  경쟁하지 않도록 하세요.

### rwlock — 읽기/쓰기 락

여러 읽기 스레드가 동시에 읽기 락을 보유할 수 있고, 쓰기 락은 배타적입니다. 쓰기 우선:
쓰기 스레드가 대기하면 새 읽기 스레드는 줄을 서므로 쓰기 스레드가 굶지 않습니다. 상태 워드의
하위 61비트는 읽기 수, 비트 61 = 쓰기 대기 중, 비트 62 = 쓰기 보유 중입니다.

```no
rw = sync.new-rwlock()
rw.read-lock()          ; 읽기 락 획득(성공할 때까지 블록)
rw.try-read-lock()      ; 대기 없이 읽기 락 시도(bool 반환)
rw.read-unlock()        ; 읽기 락 해제
rw.write-lock()         ; 쓰기 락 획득(모든 읽기 스레드가 해제할 때까지 블록)
rw.try-write-lock()     ; 대기 없이 쓰기 락 시도(bool 반환)
rw.write-unlock()       ; 쓰기 락 해제
```

### semaphore — 카운팅 세마포어

사용 가능한 허가 수를 유지합니다: `acquire`는 허가 하나를 얻고(없으면 블록),
`release`는 허가 하나를 돌려줍니다. 특정 자원에 동시에 접근하는 스레드 수(동시성 상한)를
제한할 때 사용합니다.

```no
sem = sync.new-semaphore(2)   ; 초기 허가 2개(음수는 0으로 처리)
sem.acquire()                 ; 허가 획득(성공할 때까지 블록)
ok = sem.try-acquire()        ; 대기 없이 획득 시도; true=획득
sem.release()                 ; 허가 반환 및 대기자 깨우기
n = sem.count()               ; 현재 사용 가능한 허가 수
```

### once — 일회성 초기화 래치

여러 스레드가 동시에 `do`를 호출해도 초기화 콜백은 정확히 한 번만 실행됩니다. 나머지
호출자는 초기화가 완료될 때까지 블록한 뒤 반환합니다. 콜백 타입은 이름 있는 함수 타입
`once-cb = ()`(인자 없음, 반환값 없음)이며 일반 함수 이름을 넘깁니다.

```no
# std/sync
# std/atomic

READY = atomic.new(0)
INIT-RUNS = atomic.new(0)

init = () {
    _ = atomic.add(INIT-RUNS, 1)
    ; 초기화 작업 ...
    atomic.store(READY, 1)
}

o = sync.new-once()
ran = o.do(init)        ; 첫 호출은 init을 실행하고 true; 이후에는 false를 반환하며 실행 안 함
done = o.is-done()      ; true=초기화 완료
```

- 상태 워드: `0` 미실행, `1` 실행 중, `2` 완료. CAS `0 → 1`에 성공한 스레드가 콜백을
  실행하고, 나머지는 `== 2`를 기다립니다.
- 콜백 `f` 안에서 같은 `once`의 `do`를 재귀 호출하면 안 됩니다(자기 자신을 기다려
  데드락).

### 참고

- 언어 수준 구문과 `th` 스레드 제약: [언어 구문 · 비동기 프로그래밍](../lang/syntax.md)
- 기반 원자적 프리미티브: [원자적 연산](atomic)
- 엔드투엔드 테스트: `tests/sync.no`, `test-std/src/sync.no`
