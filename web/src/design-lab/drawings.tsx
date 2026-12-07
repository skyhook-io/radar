// Page drawings on a 96×96 grid.
// Each drawing uses the shared part vocabulary styled in design-lab.css:
// b body · b2 second body · hole recess · dt detail line · shk thick line · led small light
// k toned part · k2 second toned part · kd line on a toned part (karc, legs, arrowl: drawn in the tone).
import type { ReactElement } from 'react'
import type { PageId } from '@skyhook-io/k8s-ui'

export const PAGE_DRAWINGS: Record<PageId, ReactElement> = {
  'issues': (
    <>
      <path className="kd legs" d="M48 8V16"/><path className="kd legs" d="M22 20L27 26"/><path className="kd legs" d="M74 20L69 26"/><path className="kd legs" d="M10 44H18"/><path className="kd legs" d="M78 44H86"/><path className="k" d="M28 64V46A20 20 0 0 1 68 46V64Z"/><path className="kd" d="M38 44A10 10 0 0 1 48 34"/><rect className="b" x="20" y="62" width="56" height="12" rx="3"/><rect className="b2" x="26" y="74" width="44" height="10" rx="2.5"/><circle className="led" cx="62" cy="68" r="2"/>
    </>
  ),
  'checks': (
    <>
      <rect className="b" x="18" y="14" width="56" height="72" rx="6"/><rect className="b2" x="34" y="8" width="24" height="12" rx="3"/><rect className="hole" x="25" y="26" width="42" height="52" rx="2"/><path className="dt" d="M44 36H60M44 50H60M44 64H56"/><circle className="led" cx="34" cy="36" r="2.4"/><circle className="led" cx="34" cy="50" r="2.4"/><circle className="k" cx="70" cy="70" r="14"/><path className="kd karc" d="M63 70L68 75L77 65"/>
    </>
  ),
  'upgrade': (
    <>
      <rect className="b2" x="10" y="70" width="52" height="14" rx="3"/><rect className="b" x="10" y="52" width="52" height="14" rx="3"/><path className="dt" d="M18 59H40"/><circle className="led" cx="53" cy="59" r="2"/><rect className="b" x="10" y="34" width="52" height="14" rx="3"/><path className="dt" d="M18 41H40"/><circle className="led" cx="53" cy="41" r="2"/><path className="k" d="M70 84V40H62L77 18L92 40H84V84Z"/><path className="kd" d="M77 46V76"/>
    </>
  ),
  'vulnerabilities': (
    <>
      <path className="kd legs" d="M32 46L18 39"/><path className="kd legs" d="M31 58L16 58"/><path className="kd legs" d="M32 70L18 77"/><path className="kd legs" d="M64 46L78 39"/><path className="kd legs" d="M65 58L80 58"/><path className="kd legs" d="M64 70L78 77"/><path className="kd legs" d="M42 24L34 12M54 24L62 12"/><circle className="k2" cx="48" cy="30" r="10"/><ellipse className="k" cx="48" cy="60" rx="18" ry="23"/><path className="kd" d="M48 40V82"/><circle className="hole" cx="41" cy="54" r="3"/><circle className="hole" cx="55" cy="66" r="3"/>
    </>
  ),
  'helm': (
    <>
      <path className="shk arm" d="M57.2 51.8L83.1 62.5"/><circle className="b2" cx="83.1" cy="62.5" r="4.5"/><path className="shk arm" d="M51.8 57.2L62.5 83.1"/><circle className="b2" cx="62.5" cy="83.1" r="4.5"/><path className="shk arm" d="M44.2 57.2L33.5 83.1"/><circle className="b2" cx="33.5" cy="83.1" r="4.5"/><path className="shk arm" d="M38.8 51.8L12.9 62.5"/><circle className="b2" cx="12.9" cy="62.5" r="4.5"/><path className="shk arm" d="M38.8 44.2L12.9 33.5"/><circle className="b2" cx="12.9" cy="33.5" r="4.5"/><path className="shk arm" d="M44.2 38.8L33.5 12.9"/><circle className="b2" cx="33.5" cy="12.9" r="4.5"/><path className="shk arm" d="M51.8 38.8L62.5 12.9"/><circle className="b2" cx="62.5" cy="12.9" r="4.5"/><path className="shk arm" d="M57.2 44.2L83.1 33.5"/><circle className="b2" cx="83.1" cy="33.5" r="4.5"/><circle className="b" cx="48" cy="48" r="26"/><circle className="hole" cx="48" cy="48" r="19"/><path className="dt" d="M67.0 48.0L58.0 48.0"/><path className="dt" d="M61.4 61.4L55.1 55.1"/><path className="dt" d="M48.0 67.0L48.0 58.0"/><path className="dt" d="M34.6 61.4L40.9 55.1"/><path className="dt" d="M29.0 48.0L38.0 48.0"/><path className="dt" d="M34.6 34.6L40.9 40.9"/><path className="dt" d="M48.0 29.0L48.0 38.0"/><path className="dt" d="M61.4 34.6L55.1 40.9"/><circle className="k" cx="48" cy="48" r="9"/><circle className="kd" cx="48" cy="48" r="4"/>
    </>
  ),
  'gitops': (
    <>
      <path className="shk arm" d="M26 22V76M26 36C26 52 66 40 66 60"/><circle className="b" cx="26" cy="20" r="9"/><circle className="hole" cx="26" cy="20" r="3.5"/><circle className="b2" cx="26" cy="78" r="8"/><rect className="k" x="52" y="58" width="30" height="24" rx="5"/><path className="kd" d="M58 70H76M70 64L76 70L70 76"/>
    </>
  ),
  'applications': (
    <>
      <rect className="b" x="12" y="12" width="32" height="32" rx="7"/><path className="dt" d="M20 24H36M20 32H30"/><rect className="b2" x="52" y="12" width="32" height="32" rx="7"/><circle className="led" cx="68" cy="28" r="3"/><rect className="b2" x="12" y="52" width="32" height="32" rx="7"/><path className="dt" d="M20 64H36M20 72H32"/><rect className="k" x="52" y="52" width="32" height="32" rx="7"/><circle className="kd" cx="68" cy="68" r="7"/>
    </>
  ),
  'cost': (
    <>
      <circle className="b" cx="62" cy="30" r="20"/><circle className="dt" cx="62" cy="30" r="15"/><text className="sym" x="62" y="37.5" textAnchor="middle">$</text><path className="b" d="M11 72V77C11 80 18 82 26 82S41 80 41 77V72Z"/><ellipse className="b2" cx="26" cy="72" rx="15" ry="5"/><path className="b" d="M11 64V69C11 72 18 74 26 74S41 72 41 69V64Z"/><ellipse className="b2" cx="26" cy="64" rx="15" ry="5"/><path className="b" d="M11 56V61C11 64 18 66 26 66S41 64 41 61V56Z"/><ellipse className="b2" cx="26" cy="56" rx="15" ry="5"/><path className="b" d="M11 48V53C11 56 18 58 26 58S41 56 41 53V48Z"/><ellipse className="b2" cx="26" cy="48" rx="15" ry="5"/><path className="b" d="M11 40V45C11 48 18 50 26 50S41 48 41 45V40Z"/><ellipse className="b2" cx="26" cy="40" rx="15" ry="5"/><path className="k" d="M45 72V77C45 80 52 82 60 82S75 80 75 77V72Z"/><ellipse className="k2" cx="60" cy="72" rx="15" ry="5"/><path className="k" d="M45 64V69C45 72 52 74 60 74S75 72 75 69V64Z"/><ellipse className="k2" cx="60" cy="64" rx="15" ry="5"/>
    </>
  ),
  'capacity': (
    <>
      <rect className="b" x="12" y="8" width="42" height="80" rx="5"/><rect className="b2" x="17" y="15" width="32" height="13" rx="2"/><path className="dt" d="M21 21.5H32"/><circle className="led" cx="43" cy="21.5" r="2"/><rect className="k" x="17" y="33" width="32" height="13" rx="2"/><circle className="kd" cx="43" cy="39.5" r="1.8"/><rect className="b2" x="17" y="51" width="32" height="13" rx="2"/><path className="dt" d="M21 57.5H32"/><circle className="led" cx="43" cy="57.5" r="2"/><rect className="b2" x="17" y="69" width="32" height="13" rx="2"/><path className="dt" d="M21 75.5H32"/><circle className="led" cx="43" cy="75.5" r="2"/>
    </>
  ),
  'velero': (
    <>
      <rect className="b2" x="22" y="74" width="9" height="7" rx="1.5"/><rect className="b2" x="63" y="74" width="9" height="7" rx="1.5"/><rect className="b" x="14" y="14" width="66" height="62" rx="7"/><rect className="b2" x="21" y="21" width="52" height="48" rx="4"/><rect className="hole" x="17" y="28" width="5" height="9" rx="1"/><rect className="hole" x="17" y="53" width="5" height="9" rx="1"/><circle className="k" cx="44" cy="45" r="13"/><path className="kd" d="M57.0 45.0L54.0 45.0"/><path className="kd" d="M55.3 51.5L52.7 50.0"/><path className="kd" d="M50.5 56.3L49.0 53.7"/><path className="kd" d="M44.0 58.0L44.0 55.0"/><path className="kd" d="M37.5 56.3L39.0 53.7"/><path className="kd" d="M32.7 51.5L35.3 50.0"/><path className="kd" d="M31.0 45.0L34.0 45.0"/><path className="kd" d="M32.7 38.5L35.3 40.0"/><path className="kd" d="M37.5 33.7L39.0 36.3"/><path className="kd" d="M44.0 32.0L44.0 35.0"/><path className="kd" d="M50.5 33.7L49.0 36.3"/><path className="kd" d="M55.3 38.5L52.7 40.0"/><circle className="hole" cx="44" cy="45" r="3.4"/><rect className="b" x="62" y="37" width="5" height="16" rx="2.5"/>
    </>
  ),
  'cnpg': (
    <>
      <path className="b" d="M14 20V64C14 69 25 73 38 73S62 69 62 64V20Z"/><ellipse className="b2" cx="38" cy="20" rx="24" ry="8"/><path className="dt" d="M14 35C14 40 25 44 38 44S62 40 62 35M14 50C14 55 25 59 38 59S62 55 62 50"/><path className="dt dash" d="M62 46L68 54"/><path className="k" d="M64 56V78C64 81 70 83 77 83S90 81 90 78V56Z"/><ellipse className="k2" cx="77" cy="56" rx="13" ry="4.6"/><path className="kd" d="M64 67C64 70 70 72 77 72S90 70 90 67"/>
    </>
  ),
  'substrate': (
    <>
      <path className="shk" d="M48 26V14"/><circle className="k" cx="48" cy="11" r="5"/><rect className="b2" x="12" y="38" width="8" height="16" rx="3"/><rect className="b2" x="76" y="38" width="8" height="16" rx="3"/><rect className="b" x="34" y="64" width="28" height="20" rx="4"/><rect className="b" x="18" y="24" width="60" height="44" rx="11"/><rect className="hole" x="26" y="32" width="44" height="24" rx="6"/><circle className="k" cx="39" cy="44" r="4.5"/><circle className="k" cx="57" cy="44" r="4.5"/><path className="dt" d="M42 74H54"/>
    </>
  ),
  'agent-sandbox': (
    <>
      <path className="shk arm" d="M48 18V9"/><circle className="b2" cx="48" cy="8" r="4"/><rect className="b2" x="28" y="18" width="40" height="32" rx="9"/><circle className="k" cx="40" cy="33" r="4.2"/><circle className="k" cx="56" cy="33" r="4.2"/><rect className="b" x="8" y="44" width="80" height="42" rx="6"/><rect className="hole" x="15" y="51" width="66" height="28" rx="3"/><path className="dt" d="M22 70H34M44 64H56M64 72H74"/>
    </>
  ),
  'kagent': (
    <>
      <path className="shk arm" d="M33 34V23"/><circle className="b2" cx="33" cy="20" r="4.5"/><rect className="b" x="8" y="34" width="50" height="42" rx="11"/><rect className="hole" x="15" y="42" width="36" height="22" rx="5"/><circle className="k" cx="26" cy="53" r="3.8"/><circle className="k" cx="40" cy="53" r="3.8"/><path className="dt" d="M27 70H39"/><path className="k2" d="M60 10H86A6 6 0 0 1 92 16V34A6 6 0 0 1 86 40H76L67 49V40H60A6 6 0 0 1 54 34V16A6 6 0 0 1 60 10Z"/><path className="kd" d="M62 21H84M62 29H78"/>
    </>
  ),
}
