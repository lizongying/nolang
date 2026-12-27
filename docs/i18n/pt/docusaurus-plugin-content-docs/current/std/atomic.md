---
sidebar_position: 4.6
---

## Operações atômicas (Atomic)

`std/atomic` fornece primitivas de palavra atômica com consistência sequencial (`seq_cst`) para
memória compartilhada entre threads de OS `th`. Cada primitiva baixa diretamente para instruções
atômicas de LLVM (`load atomic` / `store atomic` / `atomicrmw` / `cmpxchg` / `fence`) e não
depende de nenhuma biblioteca de runtime C externa.

### atomic.word

```no
word {
    a []i64     ; buffer (âncora de tempo de vida; não reescrever nem reatribuir entre threads)
    p i64       ; endereço da palavra i64 (codificado em ptrtoint, interno às primitivas)
}
```

Um `word` pode ser passado por valor a um procedimento `th` ou capturado em `th { ... }`: `a` é
copiado em profundidade, enquanto `p` continua apontando para a mesma palavra atômica; assim
todos os threads compartilham a mesma célula de armazenamento de 64 bits — sem sintaxe de
endereço `&x` nem `malloc/free` manual.

### API

```no
w = atomic.new(0)                 ; criar objeto de palavra atômica (valor inicial 0)
v = atomic.load(w)                ; leitura com consistência sequencial
atomic.store(w, 1)                ; escrita com consistência sequencial
old = atomic.swap(w, 2)           ; troca atômica, retorna o valor antigo
ok = atomic.compare-exchange(w, expected, desired)  ; CAS: grava se igual, retorna true
old = atomic.add(w, 1)            ; soma atômica, retorna o valor antes da soma
old = atomic.sub(w, 1)            ; subtração atômica, retorna o valor antes da subtração
old = atomic.and(w, mask)         ; AND bit a bit atômico, retorna o valor antigo
old = atomic.or(w, mask)          ; OR bit a bit atômico, retorna o valor antigo
old = atomic.xor(w, mask)         ; XOR bit a bit atômico, retorna o valor antigo
atomic.fence()                    ; barreira de memória com consistência sequencial
```

### Exemplo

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

> Palavras atômicas oferecem apenas operações em uma única palavra (`i64`). Invariantes de vários
> campos ou operações compostas em várias palavras atômicas precisam de
> `mutex` / `rwlock` / `semaphore` de [Sincronização de threads](sync).

### Veja também

- Regras de threads `th` no nível da linguagem: [Sintaxe · Programação assíncrona](../lang/syntax.md)
- Primitivas de sincronização: [Sincronização de threads](sync)
- Testes de ponta a ponta: `tests/atomic.no`
