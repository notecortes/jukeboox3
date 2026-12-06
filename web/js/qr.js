// =====================================================================
// AuraBox - Pure Vanilla JS QR Code Generator (SVG, ECC-L, Versions 1..6)
// Sin dependencias externas ni librerías Node.js
// =====================================================================

const QR_VERSIONS = [
  { ver: 1, size: 21, total: 26, data: 19, ec: 7, blocks: 1, align: [] },
  { ver: 2, size: 25, total: 44, data: 34, ec: 10, blocks: 1, align: [6, 18] },
  { ver: 3, size: 29, total: 70, data: 55, ec: 15, blocks: 1, align: [6, 22] },
  { ver: 4, size: 33, total: 100, data: 80, ec: 20, blocks: 1, align: [6, 26] },
  { ver: 5, size: 37, total: 134, data: 108, ec: 26, blocks: 1, align: [6, 30] },
  { ver: 6, size: 41, total: 172, data: 136, ec: 36, blocks: 2, align: [6, 34] }
];

// gfMul multiplica dos bytes en el cuerpo de Galois GF(256) con polinomio 0x11d.
function gfMul(a, b) {
  let r = 0;
  let x = a;
  let y = b;
  while (y > 0) {
    if (y & 1) r ^= x;
    x <<= 1;
    if (x & 0x100) x ^= 0x11d;
    y >>= 1;
  }
  return r;
}

// rsGeneratorPoly construye el polinomio generador Reed-Solomon de grado ecCount.
function rsGeneratorPoly(ecCount) {
  let poly = [1];
  let root = 1;
  for (let i = 0; i < ecCount; i++) {
    const next = new Array(poly.length + 1).fill(0);
    for (let j = 0; j < poly.length; j++) {
      next[j] ^= poly[j];
      next[j + 1] ^= gfMul(poly[j], root);
    }
    poly = next;
    root = gfMul(root, 2);
  }
  return poly;
}

// rsComputeRemainder calcula los bytes de corrección de errores Reed-Solomon.
function rsComputeRemainder(data, ecCount) {
  const gen = rsGeneratorPoly(ecCount);
  const rem = new Array(ecCount).fill(0);
  for (const b of data) {
    const factor = b ^ rem[0];
    rem.shift();
    rem.push(0);
    for (let i = 0; i < ecCount; i++) {
      rem[i] ^= gfMul(gen[i + 1], factor);
    }
  }
  return rem;
}

// encodeQRByteData codifica la cadena UTF-8 en modo Byte con relleno estándar 0xEC/0x11.
function encodeQRByteData(text, spec) {
  const bytes = new TextEncoder().encode(text);
  const bits = [];
  const pushBits = (val, len) => {
    for (let i = len - 1; i >= 0; i--) bits.push((val >>> i) & 1);
  };

  pushBits(0b0100, 4); // Modo Byte
  pushBits(bytes.length, 8); // Longitud para versiones 1..9
  for (const b of bytes) pushBits(b, 8);

  const maxBits = spec.data * 8;
  const termLen = Math.min(4, maxBits - bits.length);
  pushBits(0, termLen);
  while (bits.length % 8 !== 0) bits.push(0);

  const codewords = [];
  for (let i = 0; i < bits.length; i += 8) {
    let cw = 0;
    for (let j = 0; j < 8; j++) cw = (cw << 1) | bits[i + j];
    codewords.push(cw);
  }
  let padToggle = 0;
  while (codewords.length < spec.data) {
    codewords.push(padToggle % 2 === 0 ? 0xec : 0x11);
    padToggle++;
  }
  const numBlocks = spec.blocks || 1;
  if (numBlocks === 1) {
    const ecBytes = rsComputeRemainder(codewords, spec.ec);
    return codewords.concat(ecBytes);
  }

  const dataPerBlock = Math.floor(spec.data / numBlocks);
  const ecPerBlock = Math.floor(spec.ec / numBlocks);
  const dataBlocks = [];
  const ecBlocks = [];
  for (let b = 0; b < numBlocks; b++) {
    const slice = codewords.slice(b * dataPerBlock, (b + 1) * dataPerBlock);
    dataBlocks.push(slice);
    ecBlocks.push(rsComputeRemainder(slice, ecPerBlock));
  }
  const interleaved = [];
  for (let i = 0; i < dataPerBlock; i++) {
    for (let b = 0; b < numBlocks; b++) interleaved.push(dataBlocks[b][i]);
  }
  for (let i = 0; i < ecPerBlock; i++) {
    for (let b = 0; b < numBlocks; b++) interleaved.push(ecBlocks[b][i]);
  }
  return interleaved;
}

// buildQRMatrix construye la matriz booleana del código QR aplicando patrón de máscara 0.
function buildQRMatrix(text) {
  const bytesLen = new TextEncoder().encode(text).length;
  const spec = QR_VERSIONS.find((v) => v.data >= bytesLen + 2) || QR_VERSIONS[QR_VERSIONS.length - 1];
  const n = spec.size;
  const mod = Array.from({ length: n }, () => new Array(n).fill(false));
  const isFunc = Array.from({ length: n }, () => new Array(n).fill(false));

  const setFunc = (r, c, val) => {
    if (r >= 0 && r < n && c >= 0 && c < n) {
      mod[r][c] = val;
      isFunc[r][c] = true;
    }
  };

  // Patrones de búsqueda 7x7 + separadores
  const drawFinder = (r0, c0) => {
    for (let dr = -1; dr <= 7; dr++) {
      for (let dc = -1; dc <= 7; dc++) {
        const dist = Math.max(Math.abs(dr - 3), Math.abs(dc - 3));
        const inBounds = dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6;
        setFunc(r0 + dr, c0 + dc, inBounds && (dist === 0 || dist === 1 || dist === 3));
      }
    }
  };
  drawFinder(0, 0);
  drawFinder(0, n - 7);
  drawFinder(n - 7, 0);

  // Patrones de temporización
  for (let i = 8; i < n - 8; i++) {
    setFunc(6, i, i % 2 === 0);
    setFunc(i, 6, i % 2 === 0);
  }

  // Patrón de alineación (versiones 2..6)
  if (spec.align.length >= 2) {
    const pos = spec.align[1];
    for (let dr = -2; dr <= 2; dr++) {
      for (let dc = -2; dc <= 2; dc++) {
        const d = Math.max(Math.abs(dr), Math.abs(dc));
        setFunc(pos + dr, pos + dc, d === 0 || d === 2);
      }
    }
  }

  // Módulo oscuro obligatorio y reserva de bits de formato
  setFunc(n - 8, 8, true);
  for (let i = 0; i < 9; i++) {
    if (i !== 6) {
      isFunc[8][i] = true;
      isFunc[i][8] = true;
    }
  }
  for (let i = 0; i < 8; i++) {
    isFunc[8][n - 1 - i] = true;
    isFunc[n - 1 - i][8] = true;
  }

  // Colocación en zigzag de codewords + máscara 0 ((r + c) % 2 === 0)
  const codewords = encodeQRByteData(text, spec);
  const allBits = [];
  for (const cw of codewords) {
    for (let b = 7; b >= 0; b--) allBits.push((cw >>> b) & 1);
  }

  let bitIdx = 0;
  let upward = true;
  for (let right = n - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5;
    for (let vert = 0; vert < n; vert++) {
      const r = upward ? n - 1 - vert : vert;
      for (let j = 0; j < 2; j++) {
        const c = right - j;
        if (!isFunc[r][c]) {
          const bit = bitIdx < allBits.length ? allBits[bitIdx++] : 0;
          const masked = ((r + c) % 2 === 0) ? (bit ^ 1) : bit;
          mod[r][c] = masked === 1;
        }
      }
    }
    upward = !upward;
  }

  // Formato estándar ISO/IEC 18004: ECC-L + Máscara 0 = 0x77C4 (bit 14 MSB .. bit 0 LSB)
  const fmtBits = 0x77c4;
  for (let i = 0; i <= 5; i++) mod[i][8] = ((fmtBits >>> i) & 1) === 1;
  mod[7][8] = ((fmtBits >>> 6) & 1) === 1;
  mod[8][8] = ((fmtBits >>> 7) & 1) === 1;
  mod[8][7] = ((fmtBits >>> 8) & 1) === 1;
  for (let i = 9; i < 15; i++) mod[8][14 - i] = ((fmtBits >>> i) & 1) === 1;

  for (let i = 0; i < 8; i++) mod[8][n - 1 - i] = ((fmtBits >>> i) & 1) === 1;
  for (let i = 8; i < 15; i++) mod[n - 15 + i][8] = ((fmtBits >>> i) & 1) === 1;

  return mod;
}

// renderQRCodeSVG genera un SVG nítido y escaneable sin dependencias externas para cualquier URL local.
export function renderQRCodeSVG(text, sizePx = 220) {
  const mod = buildQRMatrix(text);
  const n = mod.length;
  const quiet = 3;
  const total = n + quiet * 2;
  let rects = '';
  for (let r = 0; r < n; r++) {
    for (let c = 0; c < n; c++) {
      if (mod[r][c]) {
        rects += `<rect x="${c + quiet}" y="${r + quiet}" width="1" height="1"/>`;
      }
    }
  }
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${sizePx}" height="${sizePx}" style="width:${sizePx}px;height:${sizePx}px;display:block;" viewBox="0 0 ${total} ${total}" shape-rendering="crispEdges" role="img" aria-label="Código QR de acceso Fiesta">
    <rect width="${total}" height="${total}" fill="#ffffff"/>
    <g fill="#0f172a">${rects}</g>
  </svg>`;
}
