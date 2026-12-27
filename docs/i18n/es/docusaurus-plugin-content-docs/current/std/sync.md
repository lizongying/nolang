---
sidebar_position: 4.5
---

## Sincronización de hilos (Sync)

`std/sync` ofrece primitivas de sincronización para memoria compartida entre hilos OS `th`:
mutex (`mutex`), variables de condición (`cond`), cerrojos de lectura/escritura (`rwlock`),
semáforos contadores (`semaphore`) y pestillos de inicialización única (`once`).

Todo el estado vive en celdas `atomic.word` en el heap (véase [Operaciones atómicas](atomic));
las estructuras solo llevan un ancla de vida útil `[]i64` y una dirección `i64`. Al pasar una
estructura a un procedimiento `th` o capturarla en `th { ... }` se copia en profundidad, pero la
dirección sigue siendo la misma, así que todos los hilos acceden al mismo estado de
sincronización.

> **No usar entre procesos hijos `pr`**: tras `fork` solo sobrevive el hilo llamador, por lo que
> el estado de los cerrojos queda inconsistente.
>
> **No competir por estos cerrojos desde corrutinas `co`**: `co` es planificación cooperativa de
> un solo hilo; un esperador que gira en vacío bloquea al planificador. Para cooperar entre
> corrutinas use `chan[T]`.

### Ejemplo rápido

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

### mutex — cerrojo de exclusión mutua

Mutex no reentrante que como mucho un hilo mantiene a la vez. No se comprueba la propiedad; el
propio titular debe liberarlo.

```no
m = sync.new-mutex()
ok = m.try-lock()    ; intentar sin esperar; true=adquirido, false=ocupado
m.lock()             ; bloquear hasta adquirir
m.unlock()           ; liberar
```

`lock` primero sondea el estado en solo lectura y luego hace el CAS (test-and-test-and-set); tras
un breve giro activo aplica retroceso exponencial durmiendo.

### cond — variable de condición

Se usa junto con un `mutex` (semántica Mesa: el llamador debe volver a comprobar su predicado en
un bucle).

```no
c = sync.new-cond()

m.lock()
(ready == false) {
    c.wait(m)        ; libera m y espera; vuelve a adquirir m antes de retornar
}
; consumir ready ...
m.unlock()

c.signal()           ; despertar al primer esperador
c.broadcast()        ; despertar a todos los esperadores actuales
```

- `cond.wait(m)` primero reserva un ticket de espera, luego libera `m`, espera a que se conceda
  el ticket y por último vuelve a adquirir `m` antes de retornar.
- `cond.signal()` concede solo el ticket más antiguo sin conceder (despierta a un esperador);
  `cond.broadcast()` concede todos los tickets reservados.
- Llame a `signal` / `broadcast` manteniendo el mismo `mutex` para evitar competir con la reserva
  de tickets en `wait`.

### rwlock — cerrojo de lectura/escritura

Varios lectores pueden mantener el cerrojo de lectura a la vez; el de escritura es exclusivo. Los
escritores tienen prioridad: cuando un escritor espera, los nuevos lectores hacen cola para que
los escritores no se mueran de hambre. La palabra de estado guarda el contador de lectores en sus
61 bits bajos, bit 61 = escritor esperando, bit 62 = escritor manteniéndolo.

```no
rw = sync.new-rwlock()
rw.read-lock()          ; adquirir cerrojo de lectura (bloquea hasta lograrlo)
rw.try-read-lock()      ; intentar cerrojo de lectura sin esperar (devuelve bool)
rw.read-unlock()        ; liberar cerrojo de lectura
rw.write-lock()         ; adquirir cerrojo de escritura (bloquea hasta que salgan los lectores)
rw.try-write-lock()     ; intentar cerrojo de escritura sin esperar (devuelve bool)
rw.write-unlock()       ; liberar cerrojo de escritura
```

### semaphore — semáforo contador

Mantiene el número de permisos disponibles: `acquire` toma uno (se bloquea si no hay ninguno),
`release` devuelve uno. Sirve para limitar cuántos hilos acceden a la vez a un recurso (límite de
concurrencia).

```no
sem = sync.new-semaphore(2)   ; empezar con 2 permisos (un valor negativo se trata como 0)
sem.acquire()                 ; tomar un permiso (bloquea hasta lograrlo)
ok = sem.try-acquire()        ; intentar tomar sin esperar; true=adquirido
sem.release()                 ; devolver un permiso y despertar esperadores
n = sem.count()               ; número actual de permisos disponibles
```

### once — pestillo de inicialización única

Cuando varios hilos llaman a `do` a la vez, el callback de inicialización se ejecuta exactamente
una vez; los demás llamadores se bloquean hasta que la inicialización termina. El tipo del
callback es el tipo de función con nombre `once-cb = ()` (sin parámetros ni resultados); se pasa
un nombre de función normal.

```no
# std/sync
# std/atomic

READY = atomic.new(0)
INIT-RUNS = atomic.new(0)

init = () {
    _ = atomic.add(INIT-RUNS, 1)
    ; trabajo de inicialización ...
    atomic.store(READY, 1)
}

o = sync.new-once()
ran = o.do(init)        ; la primera llamada ejecuta init y devuelve true; luego false sin ejecutar
done = o.is-done()      ; true=inicialización terminada
```

- Palabra de estado: `0` no ejecutado, `1` ejecutándose, `2` terminado. El hilo que gana el CAS
  `0 → 1` ejecuta el callback; los demás esperan `== 2`.
- El callback `f` no debe llamar recursivamente a `do` del mismo `once` (se esperaría a sí mismo).

### Véase también

- Sintaxis del lenguaje y reglas de hilos `th`: [Sintaxis · Programación asíncrona](../lang/syntax.md)
- Primitivas atómicas subyacentes: [Operaciones atómicas](atomic)
- Pruebas de extremo a extremo: `tests/sync.no`, `test-std/src/sync.no`
