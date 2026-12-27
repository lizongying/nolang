---
sidebar_position: 4.6
---

## Atomare Operationen (Atomic)

`std/atomic` stellt sequenziell konsistente (`seq_cst`) Atomwort-Primitive für Speicher bereit,
den `th`-OS-Threads gemeinsam nutzen. Jedes Primitiv senkt sich direkt auf LLVM-Atomics
(`load atomic` / `store atomic` / `atomicrmw` / `cmpxchg` / `fence`) und hängt von keiner
externen C-Laufzeitbibliothek ab.

### atomic.word

```no
word {
    a []i64     ; Puffer (Lebensdaueranker; zwischen Threads nicht umschreiben oder neu zuweisen)
    p i64       ; Adresse des i64-Worts (ptrtoint-kodiert, intern für die Primitive)
}
```

Ein `word` kann per Wert an eine `th`-Prozedur übergeben oder von `th { ... }` erfasst werden:
`a` wird tiefkopiert, während `p` weiter auf dasselbe Atomwort zeigt – alle Threads teilen also
dieselbe 64-Bit-Speicherzelle. Weder `&x`-Adresssyntax noch manuelles `malloc/free` sind nötig.

### API

```no
w = atomic.new(0)                 ; einzelnes Atomwort-Objekt anlegen (Startwert 0)
v = atomic.load(w)                ; sequenziell konsistentes Lesen
atomic.store(w, 1)                ; sequenziell konsistentes Schreiben
old = atomic.swap(w, 2)           ; atomarer Tausch, liefert den alten Wert
ok = atomic.compare-exchange(w, expected, desired)  ; CAS: bei Gleichheit schreiben, true liefern
old = atomic.add(w, 1)            ; atomares Addieren, liefert den Wert vor der Addition
old = atomic.sub(w, 1)            ; atomares Subtrahieren, liefert den Wert vor der Subtraktion
old = atomic.and(w, mask)         ; atomares bitweises UND, liefert den alten Wert
old = atomic.or(w, mask)          ; atomares bitweises ODER, liefert den alten Wert
old = atomic.xor(w, mask)         ; atomares bitweises XOR, liefert den alten Wert
atomic.fence()                    ; sequenziell konsistente Speicherbarriere
```

### Beispiel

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

> Atomwörter bieten nur Operationen auf einem einzelnen Wort (`i64`). Invarianten über mehrere
> Felder oder zusammengesetzte Operationen über mehrere Atomwörter brauchen
> `mutex` / `rwlock` / `semaphore` aus der [Thread-Synchronisation](sync).

### Siehe auch

- Sprachweite `th`-Thread-Regeln: [Sprachsyntax · Asynchrone Programmierung](../lang/syntax.md)
- Synchronisationsprimitive: [Thread-Synchronisation](sync)
- End-to-End-Tests: `tests/atomic.no`
