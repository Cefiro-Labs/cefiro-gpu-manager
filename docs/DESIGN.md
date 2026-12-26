# Diseño

Cefiro GPU Manager comparte la marca, el marco de navegación y los controles con Cefiro Storage Platform y Cefiro
Terminal. **La navegación se reconoce en los tres productos.** Dentro de cada página, el contenido y el espacio disponible
deciden cómo se agrupan las medidas, los avisos y las acciones.

## Lo que es de la familia

| | |
|---|---|
| Marca | Baldosa de esquinas redondas con una «C» y, dentro, lo que hace el producto. Al lado, «Cefiro» en tinta y el nombre del producto debajo, en su color |
| Marco | Cabecera a todo el ancho (marca, ámbito, utilidades), menú a la izquierda en grupos con rótulo de letra mono y página con icono, título, su ayuda y las acciones a la derecha |
| Letra | Geist para todo; IBM Plex Mono para lo que se copia o se compara: versiones, direcciones, órdenes, y las horas y los números de las gráficas |
| Tarjetas | Una superficie con borde de 1 px. Dentro no hay más tarjetas: hay secciones y filas separadas por líneas, de lado a lado. Lo que se hace con todo ello va en el pie |
| Cifras | Una franja con divisiones. Si falta espacio se reparte en dos filas y conserva el orden de lectura |
| Estado | Verde, ámbar y rojo solo dicen cómo está algo, y siempre con un icono o una palabra |
| Color de acento | Destaca la opción activa, los enlaces y la acción principal. Los rótulos del menú y las acciones secundarias usan tinta neutra |

## Lo que es solo de este producto

- **El violeta.** El azul es de Storage, el naranja de Terminal, y verde, ámbar y rojo ya son estados. Los grises llevan
  una pizca del mismo tono. La marca tiene el suyo, más vivo que el acento e igual en claro y en oscuro.
- **La tarjeta partida.** Es el dibujo de la marca, del resumen y del selector de tarjeta: la memoria a escala, con cada
  partición tan ancha como lo que ocupa.
  Si algún nombre o valor no cabe en el resumen, se conserva la escala y se leen todos en una leyenda debajo.
- **Las láminas.** Recuerdan las aletas de un disipador. Aparecen en los rótulos y en la página de entrada. Junto al
  título se dibujan con poco contraste y solo si queda sitio y no hay acciones en esa cabecera.
- **El fondo.** Un gris muy claro en el tema claro y gris oscuro en el oscuro, con un tinte violeta suave en el extremo
  derecho (`--canvas`). El contraste con `--surface` separa las secciones sin recargar los bordes.
- **Los colores de las particiones.** `--c1` a `--c8` significan una partición, la misma en todas las páginas, y nada más.
  Van en este orden porque así las que se tocan se distinguen también con daltonismo; no los cambies sin comprobarlo.
- **Los tonos de las gráficas.** Dos por cada clase de medida: trabajo (`--accent`, `--use-2`), calor y consumo (`--heat`,
  `--heat-2`) y memoria (`--memory`, `--memory-2`). Son vecinos del violeta y ninguno es el de una partición.

## Cambiar el color

Está en un solo sitio, al principio de `web/src/app.css`, para el tema claro y para el oscuro: `--accent` y los que lo
acompañan (`--accent-strong`, `--accent-soft`, `--on-accent`), los de la marca (`--mark`, `--mark-part`) y los tonos de
las gráficas. El icono de la pestaña, `web/public/favicon.svg`, lleva los suyos escritos dentro. Comprueba que el texto en
acento llega a un contraste de 4,5:1 sobre `--surface` y sobre `--accent-soft`, que cada línea de una gráfica llega a 3:1
sobre `--surface`, y que las dos de una pareja se distinguen con daltonismo.

## Ancho

La página ocupa todo el navegador: `main` no tiene ancho máximo. Lo que se limita es la línea de texto corrido, no la
tarjeta que lo contiene. Cada página reparte sus columnas con `@container page (…)`, según el sitio que hay y no según la
ventana, y las columnas son las justas para que ninguna fila termine en un hueco. En un ancho intermedio, cuatro
opciones se reparten en dos filas de dos y cinco en una de tres y otra de dos. En el resumen caben dos GPU por fila
cuando la página tiene al menos 1560 px. La última ocupa todo el ancho si queda sola.

En las páginas de una tarjeta se identifican el modelo y la dirección PCI aunque solo haya una. En pantallas estrechas
el nombre del equipo pasa al menú. Al revisar un plan se mantienen a la vista el equipo y, si corresponde, la dirección
completa de la tarjeta. El primer control de teclado permite saltar al contenido.

## Ayudar sin estorbar

Es el orden de todas las páginas en las que se decide algo:

1. **Elegir.** Unas pocas opciones ya hechas (`Choice`, dentro de `.choices`), cada una con para qué sirve en una línea y
   lo que cuesta (`no`). Lo que se gana (`yes`) va en su ayuda. Una recomendada, y solo si hay motivo.
2. **Ver qué hará.** En la misma página, con los nombres de lo que se toca y antes de pulsar nada.
3. **Tocarlo a mano.** Todo lo de debajo, entero, en «A medida» o en un desplegable. Nunca se quita nada para simplificar.

Lo que no se puede hacer se enseña igual, con el motivo y con lo que falta. Nada se aplica de una vez: cada cambio pasa por
su plan, con lo que se pierde a la vista.

### Lo justo a la vista, el resto en el «?»

`Help` es el signo de interrogación que va al lado de un nombre (`.helped`) y explica más a quien lo pulsa. La pregunta para
saber dónde va una frase es: **si alguien no la lee, ¿puede perder algo o quedarse sin saber qué hacer?**

| Se ve siempre | Va en el «?» |
|---|---|
| Cómo está algo ahora, con su cifra o su palabra | Qué es, cómo funciona y por qué |
| Lo que se pierde, lo que está en uso y lo que hay que apagar o desenchufar | Lo que se gana, y para qué le va bien a cada uno |
| Lo que falta y qué hacer para tenerlo | De dónde sale el dato y con qué límites |
| El motivo de que algo no se pueda | Consejos y ejemplos |

- Lo que se ve son frases cortas: un nombre, un estado, una acción. Si hacen falta dos frases, la segunda suele ser ayuda.
- Una página no explica para qué sirve debajo de su título: eso es la ayuda del título (`help` de `Page`). La frase de
  debajo (`lead`) solo está cuando dice cómo van las cosas, como en el resumen.
- El título de una página es su nombre en el menú, tal cual. Si la página pregunta algo, la pregunta va debajo (`h2`).
- Un «?» por cosa, y no más de uno por fila. Si toda una sección necesita explicarse, uno en su título.
- Un aviso (`Notice` de `warn`, `danger` o `block`) lleva a la vista lo que pasa y qué hacer; el porqué, en su ayuda (`help`).
- Lo largo que se consulta entero, como una tabla o un registro, sigue en un desplegable y no en un «?».

## Gráficas

- En el resumen, las líneas pequeñas (`Trend`) muestran los últimos cinco minutos cuando hay sitio y lecturas en vivo.
  Cada medida tiene su propia escala. Si falta el historial se conserva la cifra actual. Las líneas solo se actualizan
  mientras se ven.
- En el monitor, una tarjeta por pregunta, con la medida de ahora en grande y la línea debajo. Se puede ampliar.
  Se puede explorar con el puntero o las flechas y cerrar el detalle con Escape.
- **Se suaviza el dibujo, no el dato.** Cada punto es la media de sus vecinos, más o menos una centésima del periodo a cada
  lado. El recuadro que sale al pasar por encima dice entre qué valores se ha movido, y la cifra grande es siempre la última lectura,
  sea cual sea el periodo, o «–» si ahora no se está midiendo. Los límites y lo que va a saltos no se suavizan.
- Donde cada punto es una lectura (5 y 15 minutos), hasta dos que faltan se unen; más, es un corte y se ve. En los periodos
  largos un punto junta varias lecturas y no se une nada.
- Con dos líneas o más hay leyenda con su valor. Nunca dos escalas en una gráfica.
- Lo que pasó en los registros se marca con una raya en su minuto: gris si es normal, ámbar si conviene mirarlo, rojo si es
  un fallo, los mismos colores que en Registros. Al pasar por encima se lee qué fue.

## Registros

La línea del sistema va tal cual, en mono, con su hora. Debajo, qué significa y, si hay algo que hacer, qué. Lo que parece
grave y no lo es lo dice con esas palabras; lo que Cefiro no conoce no se explica.

## Al añadir algo

1. Busca primero una pieza que ya lo haga: `Page`, `Help`, `Notice`, `Pill`, `Strip`, `Chart`, `Needs`, `Choice`, `Splits`,
   `Copy`, `LogView`, y las clases `.panel`, `.rows`, `.figures`, `.foot`, `.choices`, `.does`, `.segmented` y `.btn` de `app.css`.
2. Un solo botón relleno a la vista por página: si ya hay algo elegido, el de lo elegido. El rojo relleno solo aparece al confirmar algo delicado.
3. Los avisos de escribir firmware, perder el golden o tocar una tarjeta en uso no se suavizan ni se esconden. En el resumen,
   los fallos preceden a los avisos. Se muestran hasta cinco, el total y un enlace al diagnóstico completo. Si falla la
   consulta, se indica el error. Si un turno carece de límite, se advierte del riesgo y se omiten las estimaciones de
   reparto de tiempo y espera máxima.
4. En la interfaz la app se llama a sí misma «Cefiro»; el nombre completo va en la marca y en los títulos.
5. Para quien la usa son «particiones». «VF» queda para los registros, los comandos y los datos técnicos.
6. Míralo en claro, en oscuro, a 360 px de ancho y a 2560.
