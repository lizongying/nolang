---
sidebar_position: 5
---

# Export

Nolang verwendet das Schlüsselwort `@` in der `lib.no`-Datei im Paket-Stammverzeichnis, um Exporteinträge zu deklarieren. Externe Pakete können beim Import über `#` nur auf diese exportierten Symbole zugreifen.

> **Hinweis**: `@` exportiert nur Symbole zwischen Nolang-Paketen und erzeugt keine C-ABI-Symbole. Um C / C++ / Rust / Go / Java / Python / C# Nolang aufrufen zu lassen, verwende stattdessen die Annotation `#{cabi='symbol'}` zusammen mit `no build --shared`. Siehe [Nolang aus Host-Sprachen aufrufen](./host-interop).

## Syntax

```no
@ path[.func]
[alias]
```

- `path` — Modulpfad (**muss mit einem Paketnamen beginnen**, z. B. `test/src/assert`, ohne `.no`-Endung)
- `func` — Optional. Zu exportierende Funktion/Konstante/Enumeration; ohne Angabe wird das ganze Modul exportiert
- `alias` — Optionaler Aliasname beim externen Import; darf `/` enthalten (z. B. `test/assert`)

## Regeln

- **Pfade müssen mit einem Paketnamen beginnen**; lokale Adressen ohne Leerzeichen wie `@/local/path` sind nicht mehr erlaubt (gleiche Regel wie bei `#`-Importen).
- **Mit Leerzeichen bedeutet „aktuelles Paket“**: `@ /mod` (ein Leerzeichen zwischen `@` und `/`) exportiert `mod.no` aus dem Paket, das `lib.no` enthält — weder `@ mod/mod` noch das abgelehnte `@/mod` (ohne Leerzeichen). Ebenso importiert `# /mod` ein Modul aus dem aktuellen Paket. `no fmt` bewahrt die Form mit Leerzeichen.
- Exportanweisungen dürfen **nur** in der `lib.no`-Datei im Paket-Stammverzeichnis stehen (die einzige Ausnahme siehe nächsten Abschnitt „Globale aufrufbare Aliase")
- Ein Exporteintrag pro Zeile
- **Symbol-Export** `@ path.func [alias]`: exportiert ein Finalsymbol wie Funktion, Konstante oder Enumeration
- **Modul-Export** `@ path [alias]`: exportiert das ganze Modul. Der Alias ist optional und ist standardmäßig das letzte Segment von `path`; `@ test/src/assert` entspricht also `@ test/src/assert assert`. Ein mehrteiliger Alias wie `@ test/src/assert test/assert` macht das Modul als `# test/assert` importierbar
- Ein Modul-Export registriert nur einen Modulnamen, keinen aufrufbaren Alias; er kann keinen Typ an ein Modul binden (Typen haben keine Ebene globaler Namen)
- Von exportierten Funktionen referenzierte Strukturen, Enumerationen und andere Typen werden **automatisch exportiert**, ohne manuelle Deklaration
- Wenn eine exportierte Funktion im Modul nicht existiert, meldet der LSP einen Fehler

## Beispiel

```no
; lib.no - 包根目錄導出文件
@ package-name/src/utils.greet a
@ package-name/src/utils.hello b
@ package-name/src/math.pi
```

```no
; src/utils.no
; 定義被導出的函數
greet = (name str) {
    print('Hello, ' - name)
}

hello = () {
    print('Hi')
}
```

## Globale aufrufbare Aliase

Dieselbe Syntax, aber in **`std/global.no`** (statt in der `lib.no` eines Pakets) geschrieben, hat eine andere Bedeutung:
Sie filtert nicht die Exporte, sondern deklariert einen **globalen zweiten Namen, der aufgerufen werden kann** — der nackte Name `<alias>` ist direkt die `func` des Moduls `path`, mit exakt derselben Wirkung wie die ausgeschriebene Form `<path>.<func>(...)`.

```no
; std/global.no —— 兩種寫法，語義相同
@ std/err.new err; 導出式
err = err.new; 賦值式
```

```no
e = err('disk full', code.io); 等同 e = err.new('disk full', code.io)
m = e.msg(); 'disk full'
```

Regeln:

- Nur `std/global.no` hat diese Bedeutung; `@` in einer `lib.no` bleibt ein Exportfilter
- Die beiden Schreibweisen sind **äquivalent**, der Compiler normalisiert sie zu einer einzigen Deklaration; beide gleichzeitig zu schreiben verursacht keinen Konflikt
- Die Zuweisungsform gilt **nur in `global.no`**. In einem gewöhnlichen Programm ist `x = mod.fn` eine Variable, die einen Funktionswert hält (verwendbar als indirekter Aufruf), und wird nicht als globaler Alias behandelt
- Die rechte Seite der Zuweisungsform muss eine nackte Referenz `<Modul>.<Funktion>` sein: kein Aufruf, kein Literal, kein Feldzugriff und keine typisierte Bindung. Wenn das Ziel keine Funktion ist, wird die Deklaration automatisch unwirksam (Konstantendeklarationen wie `PI = math.PI` bleiben unberührt)
- Der Alias wirkt nur an **Stellen mit nacktem Namen**. Qualifizierte Aufrufe bleiben unberührt: `io.err(...)` bleibt der stderr-Schreiber des Moduls `io` und wird nicht vom `err`-Alias gekapert
- Auch wenn ein Modul eine gleichnamige Funktion im eigenen Modul aufruft, bleibt es unberührt (Selbstmodul-Ausnahme)
- Die **Parameterliste** des Alias stammt von der Zielfunktion; der **Rückgabetyp** wird am Aufrufpunkt von der Zielfunktion bestimmt
- Der Alias kollidiert nicht mit der `err`-Variante des eingebauten option-Typs: An Stellen, an denen ein `?T` erwartet wird (`x = err('m')` nach `x ?i64`, ein `err ->`-Match-Zweig, eine Funktion mit Rückgabetyp `?T`), ist `err(...)` weiterhin der err-Varianten-Konstruktor der Option (Tag 2)

## Importieren exportierter Symbole

Externe Pakete können beim Import über `#` nur auf die in `lib.no` deklarierten Exporteinträge zugreifen:

```no
; 导入別名 a（對應 package-name.utils.greet）
# package-name.utils.greet a
; 或者直接使用函數名
# package-name.utils.greet
```

### Zwei-Segment-Form: `# <Paketname>.<Symbol>`

Wenn das erste Segment nach `#` exakt ein **Abhängigkeitsschlüssel** ist (ein in `package.noml` deklarierter Paketname, kein Modulpfad), wird das zweite Segment als **Symbolname** in der `_Export-Tabelle_` von `lib.no` dieses Pakets behandelt. Der Compiler sucht `@ path.fn [alias]`, ermittelt die eigentliche Moduldatei und führt das Symbol als unqualifizierten Namen zusammen — der interne Modulpfad muss nicht offengelegt werden.

```no
; core/lib.no deklariert @ /src/pure.pure
# core.pure
print(pure(41))          ; 42

; falls lib.no @ /src/pure.pure p (mit Alias) deklariert
# core.p
print(p(41))             ; 42
```

Äquivalent zum vollständigen Modulpfad `# core/src/pure.pure`, nur dass der interne Pfad nicht angegeben wird. `core` muss ein deklarierter Abhängigkeitsschlüssel sein. Sowohl der Alias als auch der echte Funktionsname können als zweites Segment dienen. Ein in `lib.no` nicht gefundenes Symbol meldet `1qz0p808`. Modul-Exporte (`@ path [alias]`) verwenden weiterhin die vollständige Modulpfad-Form (`# core/src/pure.pure`); die Zwei-Segment-Form ist nur für Symbol-Exporte.

### Bewusst ungenutzte Importe: `_`-Alias

Manche Module müssen von der Einstecksdatei **direkt** importiert werden, damit ihre
Top-Level-Bindungen erzeugt werden; bei nur indirekter Abhängigkeit werden Werte
still 0 oder der Build schlägt fehl (bug #85). Solche Importe lösen einen
`unimpuse`-Hinweis aus. Ein `_`-Alias markiert sie als bewusst für Nebenwirkungen
behalten: der Import bleibt wirksam, der Hinweis verschwindet und das Modulpräfix
bleibt der übliche ShortName (`_` ist **kein** Modulalias).

```no
# glossary/src/nav _    ; Import für die Top-Level-Bindungen behalten
# glossary/src/drv      ; hier tatsächlich verwendet, ohne Alias
code = drv.dispatch()
```

Gilt nur für **Modulimporte** (`# path _`). `# path.fn _` ist die bestehende
Schreibweise, um eine Funktionsbindung zu verwerfen.

## LSP-Unterstützung

- **Zur Definition springen**: Klicke in `lib.no` auf einen exportierten Funktionsnamen oder Alias, um zur Definition in der entsprechenden Moduldatei zu springen
- **Auto-Vervollständigung**: Schlägt beim Eingeben von `@` und eines Pfads automatisch mögliche Dateipfade und Funktionsnamen vor
- **Fehlerdiagnose**: Zeigt einen Fehler an, wenn eine exportierte Funktion im Modul nicht existiert
