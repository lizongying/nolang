---
sidebar_position: 4.6
---

## 원자적 연산(Atomic)

`std/atomic`은 `th` OS 스레드 간에 공유하는 메모리용 순차 일관성(`seq_cst`) 원자적 워드
프리미티브를 제공합니다. 모든 프리미티브는 LLVM 원자 명령
(`load atomic` / `store atomic` / `atomicrmw` / `cmpxchg` / `fence`)으로 직접 내려가며
외부 C 런타임 라이브러리에 의존하지 않습니다.

### atomic.word

```no
word {
    a []i64     ; 백킹 버퍼(수명 앵커; 스레드 간에 재작성·재대입 금지)
    p i64       ; i64 워드의 주소(ptrtoint 인코딩, 프리미티브 내부용)
}
```

`word`는 `th` 프로시저에 값으로 전달하거나 `th { ... }`로 캡처할 수 있습니다: `a`는
깊은 복사되지만 `p`는 같은 원자적 워드를 가리키므로 모든 스레드가 같은 64비트 저장 셀을
공유합니다 — `&x` 주소 취득 문법도, 수동 `malloc/free`도 필요 없습니다.

### API

```no
w = atomic.new(0)                 ; 단일 워드 원자 객체 생성(초기값 0)
v = atomic.load(w)                ; 순차 일관성 읽기
atomic.store(w, 1)                ; 순차 일관성 쓰기
old = atomic.swap(w, 2)           ; 원자 스왑, 이전 값 반환
ok = atomic.compare-exchange(w, expected, desired)  ; CAS: 같으면 쓰고 true 반환
old = atomic.add(w, 1)            ; 원자 더하기, 더하기 전 이전 값 반환
old = atomic.sub(w, 1)            ; 원자 빼기, 빼기 전 이전 값 반환
old = atomic.and(w, mask)         ; 원자 비트 AND, 이전 값 반환
old = atomic.or(w, mask)          ; 원자 비트 OR, 이전 값 반환
old = atomic.xor(w, mask)         ; 원자 비트 XOR, 이전 값 반환
atomic.fence()                    ; 순차 일관성 메모리 펜스
```

### 예제

```no
# std/atomic

counter = atomic.new(0)

work = (c atomic.word) {
    1000 * {
        _ = atomic.add(c, 1)
    }
}

awy {
    8 * {
        th work(counter)
    }
}
print(atomic.load(counter))   ; => 8000
```

> 원자적 워드는 단일 워드(`i64`) 연산만 제공합니다. 여러 필드의 불변식이나 여러 원자적
> 워드에 걸친 복합 연산에는 [스레드 동기화](sync)의 `mutex` / `rwlock` / `semaphore`를
> 함께 사용하세요.

### 참고

- 언어 수준 `th` 스레드 제약: [언어 구문 · 비동기 프로그래밍](../lang/syntax.md)
- 동기화 프리미티브: [스레드 동기화](sync)
- 엔드투엔드 테스트: `tests/atomic.no`
