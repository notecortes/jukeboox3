# Control por Voz con Amazon Alexa y Echo Dot (AuraBox)
nombre del equipo: rocola musical

Esta guía explica cómo vincular **cualquier altavoz Amazon Echo / Echo Dot** con tu reproductor **AuraBox** en Raspberry Pi utilizando una **Skill privada gratuita** (sin publicar en la tienda de Amazon, sin cuotas ni servidores en la nube de terceros).

Permite **dos modos de reproducción intercambiables por voz**:
1. **Sonar en la Raspberry Pi (DAC Hi-Fi / amplificador):** pides una canción, álbum, Smart Mix, playlist o radio y AuraBox la reproduce al máximo nivel Hi-Fi (MPD + Bit-Perfect/CamillaDSP) en tu equipo de música.
2. **Sonar directamente en el Echo Dot (`AudioPlayer`):** añades *«aquí»* o *«en el Echo»* y AuraBox envía la música por HTTPS firmado directamente al altavoz Echo (MP3/AAC/M4A sin CPU extra, y transcodificación automática a MP3 320 kbps para FLAC/OGG/OPUS/WAV). Además puedes pasar lo que suena de la Raspberry Pi al Echo y viceversa sobre la marcha.

---

## Arquitectura de Seguridad

* **Puerto aislado (`127.0.0.1:4083`):** AuraBox expone una pasarela separada del panel web principal (`4080`/`4443`). Por `4083` **únicamente** existen `/api/alexa`, `/api/alexa/media`, `/api/alexa/radio` y `/health`. Tu interfaz web, ajustes y credenciales del NAS **nunca quedan expuestos a Internet**.
* **Autenticación criptográfica oficial de Amazon:** Cada `POST /api/alexa` verifica:
  1. Que la cabecera `SignatureCertChainUrl` apunte estrictamente a `https://s3.amazonaws.com/echo.api/...`.
  2. La cadena de certificados X.509 de Amazon (`echo-api.amazon.com`) con validación de fechas.
  3. La firma RSA `Signature-256` (o `Signature`) sobre el cuerpo exacto de la petición.
  4. Marca temporal `<= 150 segundos` (protección anti-replay).
  5. Tu `ALEXA_SKILL_ID` único configurado en `.env`.
* **Enlaces de audio firmados (HMAC-SHA256):** Cuando el Echo reproduce una pista o emisora, recibe una URL temporal firmada con HMAC-SHA256 (`/api/alexa/media?...` o `/api/alexa/radio?...`) con caducidad de 6 horas y validación estricta de rutas y bloqueo anti-SSRF.

---

## Requisitos Previos

1. **AuraBox** actualizado e instalado en tu Raspberry Pi (con Docker y Docker Compose).
2. Cuenta de **Amazon Developer** gratuita (<https://developer.amazon.com/alexa/console/ask>) iniciada con **el mismo correo/cuenta Amazon** donde tienes registrados tus Echo Dot en la app Alexa.
3. Un túnel HTTPS con certificado público en puerto `443` apuntando únicamente a `http://127.0.0.1:4083` en tu Raspberry Pi (elige **Opción A** u **Opción B** más abajo).
   > **Importante:** Amazon Echo exige certificados HTTPS de una autoridad pública real (Let's Encrypt / Cloudflare). El certificado local autofirmado de AuraBox (`4443`) sirve para móviles y PCs en tu red LAN, pero los servidores de Alexa no lo aceptan para webhooks ni para `AudioPlayer`.

---

## Paso 1: Crear la URL HTTPS pública apuntando solo al puerto `4083`

### Opción A (Recomendada, sin dominio propio): Tailscale Funnel

1. Crea una cuenta gratuita en <https://tailscale.com> e instala Tailscale en la Raspberry Pi:
   ```bash
   curl -fsSL https://tailscale.com/install.sh | sh
   sudo tailscale up
   ```
2. Entra en tu panel de Tailscale (<https://login.tailscale.com/admin/dns>):
   * Activa **MagicDNS**.
   * Activa **HTTPS Certificates**.
   * En **Access Controls** añade permisos de **Funnel** si Tailscale te lo pide al ejecutar el paso siguiente (Tailscale suele darte un enlace directo de 1 clic en la terminal para activarlo).
3. Publica **exclusivamente el puerto `4083`** con HTTPS automático:
   ```bash
   sudo tailscale funnel --bg 4083
   ```
4. Consulta tu dominio HTTPS público ejecutando:
   ```bash
   tailscale funnel status
   ```
   Verás una dirección como `https://raspberrypi.tail12345.ts.net`. **Apunta esa URL** (sin barra final ni rutas extra).

---

### Opción B (Si ya tienes un dominio propio): Cloudflare Tunnel (`cloudflared`)

1. Inicia sesión en Cloudflare Zero Trust (<https://one.dash.cloudflare.com/>) → **Networks → Tunnels → Create a tunnel → Cloudflared**.
2. Instala el conector `cloudflared` en tu Raspberry Pi siguiendo las instrucciones del asistente.
3. Añade un **Public Hostname**:
   * **Subdomain:** `alexa` (por ejemplo `alexa.tudominio.com`)
   * **Type:** `HTTP`
   * **URL:** `127.0.0.1:4083`

Tu URL pública será `https://alexa.tudominio.com`.

---

## Paso 2: Crear y configurar tu Skill privada en Amazon Developer Console

1. Entra en <https://developer.amazon.com/alexa/console/ask> con la **misma cuenta Amazon de tus Echo Dot** y pulsa **Create Skill**.
2. Completa los datos iniciales:
   * **Skill name:** `AuraBox`
   * **Primary locale:** `Spanish (ES)` *(o el español que usen tus Echo)*
   * **Choose a model to add to your skill:** `Custom`
   * **Choose a method to host your skill's backend resources:** `Provision your own`
   * Pulsa **Create skill** (y si pide elegir plantilla, selecciona **Start from Scratch**).
3. En la barra lateral izquierda ve a **Interaction Model → JSON Editor**:
   * Abre el archivo [`docs/alexa-model-es.json`](alexa-model-es.json) de este repositorio, copia todo su contenido y pégalo en el **JSON Editor** (o súbelo con *Drop/Import JSON file*).
   * Pulsa **Save Model** y después **Build Model** (tardará ~20-40 segundos en compilar los intents y sinónimos).
4. Ve a **Interfaces** en la barra lateral izquierda:
   * Activa **Audio Player** (*ON*).
   * Pulsa **Save Interfaces** y vuelve a pulsar **Build Model** si te lo pide.
5. Ve a **Endpoint** en la barra lateral izquierda:
   * Copia el **Your Skill ID** que aparece arriba (`amzn1.ask.skill.xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx`).
   * Selecciona **HTTPS**.
   * En **Default Region** pega tu URL pública terminada en `/api/alexa`:
     * Tailscale: `https://raspberrypi.tail12345.ts.net/api/alexa`
     * Cloudflare: `https://alexa.tudominio.com/api/alexa`
   * En el desplegable **Select SSL certificate type**, elige:
     `My development endpoint has a certificate from a trusted certificate authority`
   * Pulsa **Save Endpoints**.
6. Ve a la pestaña superior **Test**:
   * En el desplegable *«Skill testing is enabled in:»* selecciona **`Development`** (en cuanto está en `Development`, Amazon sincroniza automáticamente la Skill privada con todos tus Echo Dot asociados a esa misma cuenta). **No hace falta pulsar Submit ni certificar/publicar la Skill.**

---

## Paso 3: Guardar credenciales en AuraBox y reiniciar el contenedor

1. En tu Raspberry Pi, edita `.env` en la carpeta del proyecto:
   ```bash
   cd ~/aurabox
   nano .env
   ```
   Añade o rellena estas líneas con tus datos reales:
   ```dotenv
   ALEXA_PORT=4083
   ALEXA_SKILL_ID=amzn1.ask.skill.xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx
   ALEXA_PUBLIC_URL=https://raspberrypi.tail12345.ts.net
   ALEXA_VERIFY_SIGNATURE=true
   ```
   *(Protege el archivo con `chmod 600 .env`)*
2. Reconstruye y arranca el servicio para cargar la pasarela Alexa y los codificadores de compatibilidad:
   ```bash
   sudo COMPOSE_PARALLEL_LIMIT=1 docker compose up -d --build
   ```
3. Verifica que todo está escuchando y conectado:
   * En la propia Raspberry Pi:
     ```bash
     curl -s http://127.0.0.1:4080/api/alexa/status
     curl -s http://127.0.0.1:4083/health
     ```
   * En la web/PWA de AuraBox ve a **Ajustes → Control por Voz (Amazon Alexa / Echo Dot)**: verás la tarjeta en verde indicando **Pasarela Alexa conectada**.

---

## Paso 4: Probar comandos por voz en tu Echo Dot

Una vez compilado el modelo y activado *Development* en la consola, ya puedes hablar directamente a cualquiera de tus Echo:

### Hacer sonar música en la Raspberry Pi (DAC Hi-Fi)
* *«Alexa, pide a Aura Box poner Queen»*
* *«Alexa, pide a Aura Box poner Bohemian Rhapsody de Queen»*
* *«Alexa, dile a Aura Box que ponga el álbum Dark Side of the Moon»*
* *«Alexa, pide a Aura Box un Smart Mix de Pink Floyd»*
* *«Alexa, pide a Aura Box un Smart Mix de los 80»*
* *«Alexa, dile a Aura Box pon la radio RNE Radio 3»*
* *«Alexa, pide a Aura Box poner la playlist Viaje»*
* *«Alexa, pide a Aura Box poner mis favoritas»*

### Hacer sonar música en el propio altavoz Echo Dot
Añade **«aquí»**, **«en el Echo»** o **«en este altavoz»**:
* *«Alexa, pide a Aura Box poner Queen aquí»*
* *«Alexa, pide a Aura Box un Smart Mix de los 90 en este altavoz»*
* *«Alexa, dile a Aura Box pon la emisora Radio Clásica aquí»*
* *«Alexa, pide a Aura Box poner mis favoritas en el Echo»*

### Cambiar de altavoz en caliente y controlar la reproducción
* *«Alexa, dile a Aura Box cambia la música al Echo»* *(pausa la Pi y sigue sonando en el Echo Dot)*
* *«Alexa, dile a Aura Box pasa la música a la Raspberry»* *(detiene el Echo y la envía al amplificador Hi-Fi)*
* *«Alexa, siguiente»* / *«Alexa, anterior»* / *«Alexa, para»* / *«Alexa, reanuda»*
* *«Alexa, pide a Aura Box subir el volumen»* / *«pon el volumen al 45»* *(en la Raspberry Pi, respetando siempre el límite máximo de seguridad)*
* *«Alexa, pregunta a Aura Box qué está sonando»*

---

## Truco opcional: Rutinas de Alexa para comandos cortos

Si no quieres decir *«pide a Aura Box...»* en acciones cotidianas:
1. Abre la app **Alexa** en el móvil → **Más → Rutinas → +**.
2. **Cuando:** *Voz* → por ejemplo `Pon música de los ochenta` o `Enciende la música`.
3. **Acción:** *Personalizado* → escribe `pide a aura box un smart mix de los 80`.

---

## Diagnóstico rápido

* **Alexa dice «Hubo un problema con la respuesta de la Skill solicitada»:**
  * Revisa en la Pi los logs en directo mientras hablas al Echo:
    ```bash
    docker compose logs -f aurabox
    ```
  * Verifica que `ALEXA_SKILL_ID` en `.env` coincide exactamente con el de **Endpoint → Your Skill ID** y que el campo **Endpoint HTTPS** termina en `/api/alexa`.
  * Comprueba que tu túnel HTTPS responde desde fuera: `curl -I https://TU_DOMINIO/health` debe devolver `HTTP/2 200`.
* **Una canción FLAC o OGG no arranca en el Echo Dot (en la Pi funciona normal):**
  * Asegúrate de haber reconstruido la imagen (`docker compose up -d --build`) para incluir `flac`, `lame`, `sox`, `opus-tools` y `vorbis-tools`.
  * Comprueba que `ALEXA_PUBLIC_URL` en `.env` empieza por `https://` y coincide con tu dominio público.
