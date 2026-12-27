---
sidebar_position: 3
---

# Biblioteca estándar

La biblioteca estándar de Nolang (`src/std/`) contiene más de 80 módulos, que cubren formato, matemáticas, cadenas, estructuras de datos, codificación y decodificación, cifrado, compresión, operaciones con archivos, abstracciones de E/S, corrutinas asíncronas, detección de tipos de archivo, etc.

Uso: `# std/xxx` (los módulos principales no requieren importación).

> **La sintaxis antigua `use std/xxx` todavía funciona, pero está obsoleta (deprecated); se recomienda usar la nueva sintaxis `# std/xxx`.**

> **Nota: Todos los ejemplos de código de este documento siguen la regla de «una instrucción por línea»: está prohibido usar punto y coma `;` o comas `,` para escribir varias instrucciones en una misma línea.** Por ejemplo, `out = from-i64(v), out = from-u64(v)` es incorrecto y debe dividirse en varias líneas.

> **Reutiliza primero, no reinventes la rueda.** Cuando necesites una función, consulta primero la biblioteca estándar (los módulos listados en esta página; los módulos principales no requieren importación). Si no está, usa `no search <palabra clave>` para buscar paquetes de la comunidad nohub, `no info <paquete>` para ver los comandos de instalación/importación y `no docs <paquete>` para la documentación; añade uno adecuado con `no add <tool>[:<version>]@<host>/<owner>/<repo>` (usa `no install` para una herramienta binaria). Solo escríbelo tú mismo si ni la biblioteca ni el paquete cubren la necesidad.

---

## Categorías de módulos

- [Tipos básicos](basic-types)
- [Biblioteca principal](core-library)
- [Sistema operativo y archivos](os-and-files)
- [Hora y fecha](time-and-date)
- [Registro](logging)
- [Estructuras de datos](data-structures)
- [Base de datos](database)
- [Codificación](encoding)
- [Archivos comprimidos](archives)
- [Criptografía y hash](crypto)
- [Intercambio de datos](data-exchange)
- [Sincronización de hilos](sync)
- [Operaciones atómicas](atomic)
- [Otros](others)
- [Resumen de módulos](module-overview)
