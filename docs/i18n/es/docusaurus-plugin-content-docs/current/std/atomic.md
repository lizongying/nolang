---
sidebar_position: 4.6
---

## Operaciones atómicas (Atomic)

`std/atomic` ofrece primitivas de palabra atómica con coherencia secuencial (`seq_cst`) para
memoria compartida entre hilos OS `th`. Cada primitiva se reduce directamente a instrucciones
atómicas de LLVM (`load atomic` / `store atomic` / `atomicrmw` / `cmpxchg` / `fence`) y no depende
de ninguna biblioteca de tiempo de ejecución C externa.

### atomic.word

```no
word {
    a []i64     ; búfer (ancla de vida útil; no reescribir ni reasignar entre hilos)
    p i64       ; dirección de la palabra i64 (codificada con ptrtoint, interna a las primitivas)
}
```

Un `word` se puede pasar por valor a un procedimiento `th` o capturar en `th { ... }`: `a` se
copia en profundidad, mientras que `p` sigue apuntando a la misma palabra atómica; así todos los
hilos comparten la misma celda de almacenamiento de 64 bits, sin sintaxis de dirección `&x` ni
`malloc/free` manual.

### API

```no
w = atomic.new(0)                 ; crear un objeto de palabra atómica (valor inicial 0)
v = atomic.load(w)                ; lectura con coherencia secuencial
atomic.store(w, 1)                ; escritura con coherencia secuencial
old = atomic.swap(w, 2)           ; intercambio atómico, devuelve el valor anterior
ok = atomic.compare-exchange(w, expected, desired)  ; CAS: escribe si coincide, devuelve true
old = atomic.add(w, 1)            ; suma atómica, devuelve el valor previo a la suma
old = atomic.sub(w, 1)            ; resta atómica, devuelve el valor previo a la resta
old = atomic.and(w, mask)         ; AND bit a bit atómico, devuelve el valor anterior
old = atomic.or(w, mask)          ; OR bit a bit atómico, devuelve el valor anterior
old = atomic.xor(w, mask)         ; XOR bit a bit atómico, devuelve el valor anterior
atomic.fence()                    ; barrera de memoria con coherencia secuencial
```

### Ejemplo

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

> Las palabras atómicas solo ofrecen operaciones sobre una única palabra (`i64`). Los invariantes
> de varios campos o las operaciones compuestas sobre varias palabras atómicas necesitan
> `mutex` / `rwlock` / `semaphore` de [Sincronización de hilos](sync).

### Véase también

- Reglas de hilos `th` a nivel de lenguaje: [Sintaxis · Programación asíncrona](../lang/syntax.md)
- Primitivas de sincronización: [Sincronización de hilos](sync)
- Pruebas de extremo a extremo: `tests/atomic.no`
