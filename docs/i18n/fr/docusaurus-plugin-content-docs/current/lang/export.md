---
sidebar_position: 5
---

# Export

Nolang utilise le mot-clé `@` dans le fichier `lib.no` à la racine du paquet pour déclarer les éléments exportés. Les paquets externes ne peuvent accéder qu'à ces symboles exportés lorsqu'ils importent via `#`.

> **Note** : `@` ne gère que l'exportation des symboles entre paquets Nolang et ne produit pas de symboles ABI C. Pour permettre à C / C++ / Rust / Go / Java / Python / C# d'appeler Nolang, utilisez plutôt l'annotation `#{cabi='symbol'}` avec `no build --shared`. Voir [Appeler Nolang depuis les langages hôtes](./host-interop).

## Syntaxe

```no
@ path[.func]
[alias]
```

- `path` — Chemin du module (**doit commencer par un nom de paquet**, p. ex. `test/src/assert`, sans l'extension `.no`)
- `func` — Optionnel. Fonction/constante/énumération à exporter ; omis, le module entier est exporté
- `alias` — Alias optionnel utilisé lors de l'import externe ; peut contenir `/` (ex. `test/assert`)

## Règles

- **Les chemins doivent commencer par un nom de paquet** ; les adresses locales sans espace comme `@/local/path` ne sont plus autorisées (même règle que les imports `#`).
- **La forme avec espace signifie « paquet courant »** : `@ /mod` (un espace entre `@` et `/`) exporte `mod.no` du paquet contenant `lib.no` ; ce n'est ni `@ mod/mod`, ni `@/mod` (sans espace, rejeté). De même, `# /mod` importe un module du paquet courant. `no fmt` préserve la forme avec espace.
- Les instructions d'export ne peuvent **être écrites que** dans le fichier `lib.no` à la racine du paquet (la seule exception est la section suivante, « Aliases appelables globaux »)
- Un élément exporté par ligne
- **Export de symbole** `@ path.func [alias]` : exporte une fonction, une constante ou une énumération du module
- **Export de module** `@ path [alias]` : exporte le module entier. L'alias est facultatif et vaut par défaut le dernier segment de `path` ; `@ test/src/assert` équivaut donc à `@ test/src/assert assert`. Un alias en plusieurs segments comme `@ test/src/assert test/assert` rend le module importable via `# test/assert`
- Un export de module n'enregistre qu'un nom de module, pas un alias appelable ; il ne peut pas lier un type à un module (les types n'ont pas de couche de nom global)
- Les structures, énumérations et autres types référencés par une fonction exportée sont **automatiquement exportés**, sans déclaration manuelle
- Si une fonction exportée n'existe pas dans le module, le LSP signale une erreur

## Exemple

```no
; lib.no - fichier d'export à la racine du paquet
@ package-name/src/utils.greet a
@ package-name/src/utils.hello b
@ package-name/src/math.pi
```

```no
; src/utils.no
; Définition des fonctions exportées
greet = (name str) {
    print('Hello, ' - name)
}

hello = () {
    print('Hi')
}
```

## Aliases appelables globaux

La même déclaration, écrite dans **`std/global.no`** plutôt que dans le `lib.no` d'un paquet, a un sens différent :
elle ne filtre pas les exports, mais déclare un **second nom global appelable**. Le nom nu `<alias>` est simplement
la `func` du module `path` — exactement comme si l'on avait écrit `<path>.<func>(...)`.

```no
; std/global.no — deux écritures, même sens
@ std/err.new err; style export
err = err.new; style affectation
```

```no
e = err('disk full', code.io); identique à e = err.new('disk full', code.io)
m = e.msg(); 'disk full'
```

Règles :

- Seul `std/global.no` a ce sens ; `@` dans un `lib.no` reste un filtre d'export
- Les deux écritures sont **équivalentes** — le compilateur les normalise en une seule déclaration, et les écrire toutes deux ne crée pas de conflit
- L'écriture par affectation n'est valable **que dans `global.no`**. Dans un programme ordinaire, `x = mod.fn` est une
  variable contenant une valeur de fonction (utilisable comme appel indirect), et non un alias global
- Le côté droit de l'affectation doit être une référence nue `<module>.<fonction>` : ni un appel, ni un littéral, ni
  une lecture de champ, ni un liaison typée. Lorsque la cible n'est pas une fonction, la déclaration n'a simplement aucun effet
  (les déclarations de constantes comme `PI = math.PI` ne sont pas affectées)
- L'alias ne s'applique qu'aux **appels par nom nu**. Les appels qualifiés ne sont pas affectés : `io.err(...)` reste le
  writer stderr du module `io` et n'est pas capturé par l'alias `err`
- Un module appelant sa propre fonction de même nom n'est pas affecté (exclusion du module lui-même)
- La **liste de paramètres** de l'alias provient de la cible ; le **type de résultat** est déterminé au point d'appel par la fonction cible
- L'alias n'entre pas en conflit avec la variante `err` de l'option intégrée : là où un type option est attendu
  (`x = err('m')` après `x ?i64`, une branche de match `err ->`, une fonction retournant `?T`),
  `err(...)` reste le constructeur de la variante err de l'option (tag 2)

## Importer des symboles exportés

Les paquets externes ne peuvent accéder qu'aux éléments exportés déclarés dans `lib.no` lorsqu'ils importent via `#` :

```no
; Import de l'alias a (correspond à package-name.utils.greet)
# package-name.utils.greet a
; Ou utilisez directement le nom de la fonction
# package-name.utils.greet
```

### Forme à deux segments : `# <nom de paquet>.<symbole>`

Lorsque le premier segment après `#` est exactement une **clé de dépendance** (nom de paquet déclaré dans `package.noml`, et non un chemin de module), le second segment est traité comme un **nom de symbole** dans la table d'export de `lib.no` de ce paquet. Le compilateur recherche `@ path.fn [alias]`, résout le fichier de module réel et fusionne le symbole sous un nom nu — le chemin interne du module n'a pas besoin d'être exposé.

```no
; core/lib.no déclare @ /src/pure.pure
# core.pure
print(pure(41))          ; 42

; si lib.no déclare @ /src/pure.pure p (avec un alias)
# core.p
print(p(41))             ; 42
```

Équivalent au chemin de module complet `# core/src/pure.pure`, sauf que le chemin interne n'est pas écrit. `core` doit être une clé de dépendance déclarée. L'alias et le vrai nom de fonction peuvent tous deux servir de second segment. Un symbole introuvable dans `lib.no` rapporte `1qz0p808`. Les exports de module (`@ path [alias]`) utilisent toujours la forme du chemin de module complet (`# core/src/pure.pure`) ; la forme à deux segments est réservée aux exports de symboles.

### Importations volontairement inutilisées : alias `_`

Certains modules doivent être importés **directement** par le fichier d'entrée pour que
leurs liaisons de niveau supérieur soient générées ; par dépendance indirecte, les
valeurs deviennent silencieusement 0 ou la compilation échoue (bug #85). Un tel import
déclenche l'indice `unimpuse`. L'alias `_` le marque explicitement comme conservé pour
ses effets de bord : l'import reste actif, l'indice disparaît et le préfixe du module
reste son ShortName habituel (`_` n'est **pas** un alias de module).

```no
# glossary/src/nav _    ; conservé pour générer les liaisons de niveau supérieur
# glossary/src/drv      ; réellement utilisé ici, sans alias
code = drv.dispatch()
```

Cela ne concerne que les **importations de module** (`# path _`). `# path.fn _` est la
forme existante pour écarter la liaison de la fonction.

## Prise en charge LSP

- **Aller à la définition** : cliquez sur un nom de fonction exportée ou un alias dans `lib.no` pour sauter à sa définition dans le fichier de module correspondant
- **Auto-complétion** : suggère automatiquement les chemins de fichiers et les noms de fonctions lors de la saisie de `@` et d'un chemin
- **Diagnostics d'erreur** : affiche une erreur lorsqu'une fonction exportée n'existe pas dans le module
