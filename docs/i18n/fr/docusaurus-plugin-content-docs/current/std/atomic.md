---
sidebar_position: 4.6
---

## Opérations atomiques (Atomic)

`std/atomic` fournit des primitives de mot atomique à cohérence séquentielle (`seq_cst`) pour la
mémoire partagée entre threads OS `th`. Chaque primitive se réduit directement à des instructions
atomiques LLVM (`load atomic` / `store atomic` / `atomicrmw` / `cmpxchg` / `fence`) et ne dépend
d'aucune bibliothèque d'exécution C externe.

### atomic.word

```no
word {
    a []i64     ; tampon (ancre de durée de vie ; ne pas réécrire ni réaffecter entre threads)
    p i64       ; adresse du mot i64 (encodée en ptrtoint, interne aux primitives)
}
```

Un `word` peut être passé par valeur à une procédure `th` ou capturé par `th { ... }` : `a` est
copié en profondeur, tandis que `p` pointe toujours vers le même mot atomique ; tous les threads
partagent donc la même cellule de stockage 64 bits — sans syntaxe d'adresse `&x` ni `malloc/free`
manuel.

### API

```no
w = atomic.new(0)                 ; créer un objet mot atomique (valeur initiale 0)
v = atomic.load(w)                ; lecture à cohérence séquentielle
atomic.store(w, 1)                ; écriture à cohérence séquentielle
old = atomic.swap(w, 2)           ; échange atomique, renvoie l'ancienne valeur
ok = atomic.compare-exchange(w, expected, desired)  ; CAS : écrit si égal, renvoie true si réussi
old = atomic.add(w, 1)            ; addition atomique, renvoie la valeur avant l'addition
old = atomic.sub(w, 1)            ; soustraction atomique, renvoie la valeur avant la soustraction
old = atomic.and(w, mask)         ; ET bit à bit atomique, renvoie l'ancienne valeur
old = atomic.or(w, mask)          ; OU bit à bit atomique, renvoie l'ancienne valeur
old = atomic.xor(w, mask)         ; XOR bit à bit atomique, renvoie l'ancienne valeur
atomic.fence()                    ; barrière mémoire à cohérence séquentielle
```

### Exemple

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

> Les mots atomiques n'offrent que des opérations sur un seul mot (`i64`). Les invariants sur
> plusieurs champs ou les opérations composées sur plusieurs mots atomiques nécessitent
> `mutex` / `rwlock` / `semaphore` de la [Synchronisation de threads](sync).

### Voir aussi

- Règles des threads `th` au niveau du langage : [Syntaxe · Programmation asynchrone](../lang/syntax.md)
- Primitives de synchronisation : [Synchronisation de threads](sync)
- Tests de bout en bout : `tests/atomic.no`
