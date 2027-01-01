import { SvgXml } from "react-native-svg";
const day: Record<string, string> = {
  skyA: "#6aa9ee",
  skyB: "#b5dbfc",
  sun: "#ffda69",
  ridge: "#80a3df",
  ridge2: "#557bc2",
  water: "#1475d5",
  deep: "#064cb8",
  foam: "#8bdbff",
  wall: "#fffdf1",
  shadow: "#bed6fa",
  shade: "#87acec",
  arch: "#143780",
  cream: "#ffe8b0",
  tile: "#1956cc",
  tile2: "#092e91",
  tile3: "#3278eb",
  flower: "#f36165",
  petal: "#db315a",
  leaf: "#064e64",
  pot: "#e57a4c",
  dayOn: "1",
  nightOn: "0",
};
const night: Record<string, string> = {
  skyA: "#11265e",
  skyB: "#786fae",
  sun: "#ffecb3",
  ridge: "#515893",
  ridge2: "#334685",
  water: "#264f99",
  deep: "#0f2863",
  foam: "#8fbef9",
  wall: "#cad8ff",
  shadow: "#7a94d2",
  shade: "#4c6caf",
  arch: "#ffce76",
  cream: "#ffdd91",
  tile: "#224cb2",
  tile2: "#112965",
  tile3: "#4777d9",
  flower: "#e3749b",
  petal: "#a73b79",
  leaf: "#072b4c",
  pot: "#ae5d59",
  dayOn: "0",
  nightOn: "1",
};
const defs = `<defs>
<linearGradient id="sky" x2="0" y2="1"><stop stop-color="var(--skyA)"/><stop offset="1" stop-color="var(--skyB)"/></linearGradient>
<linearGradient id="sea" x2=".24" y2="1"><stop stop-color="var(--water)"/><stop offset="1" stop-color="var(--deep)"/></linearGradient>
<g id="star" fill="white"><path d="M0-4 1-1 4 0 1 1 0 4-1 1-4 0-1-1Z"/></g>
<g id="starscape" fill="white">
 <use href="#star" x="48" y="75"/><use href="#star" x="137" y="19"/><use href="#star" x="258" y="79"/><use href="#star" x="315" y="33"/><use href="#star" x="452" y="51"/>
 <circle cx="89" cy="39" r="1.25"/><circle cx="157" cy="59" r="1.7"/><circle cx="278" cy="46" r="1.8"/><circle cx="29" cy="96" r="1.3"/><circle cx="205" cy="41" r="1.5"/><circle cx="294" cy="67" r="1.4"/><circle cx="104" cy="18" r="1"/><circle cx="474" cy="32" r="1.5"/><circle cx="235" cy="18" r="1.4"/>
</g>
<g id="sunset" fill="var(--sun)"><circle opacity="var(--dayOn,1)" r="36"/><path opacity="var(--nightOn,0)" d="M8-35A36 36 0 1 0 34 12A32 32 0 0 1 8-35Z"/></g>
<g id="gulls" stroke="var(--arch)" stroke-width="2.3" stroke-linecap="round" fill="none">
 <path d="M0 5q8-2 12 4Q13 2 21 0M36 21q5-3 10 1 2-5 8-6M42-12q5-1 8 2 1-4 7-6"/>
</g>
<g id="bay">
 <path fill="var(--ridge)" d="M-5-36 29-34 61-28 79-19 108-16 130-8 150-10 189-25 210-28 224-33 259-35 295-44 319-43 335-47 382-41 422-36 472-45 540-49V2H-5Z"/>
 <path fill="var(--ridge2)" d="M-4-27 21-20 27-16 73-10 112-1 96 5H-4ZM170 0 201-8 219-10 265-26 289-23 316-33 386-20 418-24 455-25 500-40 530-42V4Z"/>
 <path d="M-5 0H550V300H-5Z" fill="url(#sea)"/>
 <path fill="var(--deep)" opacity=".55" d="M-5 80Q49 59 92 64T197 34L300 2 470 19 555 0 547 300H-5Z"/>
 <path fill="var(--foam)" opacity=".36" d="M-2 11 53 5 30 10 106 9 64 13 87 16 24 16 2 20ZM123 25l80-3-19 4 59 1-70 3-17-2ZM29 41l49-7 32 2-21 2 85 1-63 2 10 4ZM268 16l43-4 31 1-35 4 12 2-66 1ZM6 108l73-18 25 3-50 13-16-2Z"/>
 <g stroke="var(--foam)" stroke-linecap="round" fill="none" stroke-width="1.55">
 <path d="M7 25h42m21-6h10m77-10h48m-75 7h15m45 29h32m8-38h41m-3 26h23M-3 60h26m11-3h39m22-9h19m43 10h39m-99 20h40m-71 7h19M4 131h66m47-32h33m16-9h19m64-9h54m-77-21h41m23 9h42m-43-42h54m8-17h11m-30 30h77"/>
 </g>
</g>
<g id="lighttrail" fill="var(--cream)" opacity=".92">
 <path d="m-20 2 39-2-2 3-43 1ZM-31 6h69l-22 2-53 1ZM-15 11h34l-3 2-49 1ZM-36 19l46-3 37 2-22 2-58 2ZM-28 28l43-4 18 2-20 2ZM-15 33h45l-21 3-28-1Z"/>
</g>
<g id="sail">
 <path fill="var(--foam)" d="M-27 3h54l-14 3-8-1-19 2ZM-14 9h28l-10 3Z"/>
 <path fill="#183765" d="M-21-3h42l-7 6h-29Z"/>
 <path d="M2-46v39h-19Z" fill="#fffdf3"/><path d="M5-36v29h13Z" fill="#ffd090"/><path stroke="#173866" stroke-width="1" d="M3-48V-3"/>
</g>

<g id="chapel">
 <g stroke="var(--wall)" stroke-linecap="round" stroke-width="4"><path d="M0-23V3M-7-16H7"/></g>
 <path fill="var(--wall)" d="M-50 52H51V194H-50Z"/>
 <path fill="var(--shadow)" d="M-50 52H51V67H-50ZM-1 67H51V194H-1Z"/>
 <path fill="var(--tile)" d="M-52 54A52 53 0 0 1 52 54Z"/>
 <path fill="var(--tile2)" d="M-6 1A52 53 0 0 1 52 54H13Q12 10-6 1"/>
 <path fill="var(--tile3)" d="M-52 54A52 53 0 0 1-3 1Q-30 9-33 54Z"/>
 <path fill="none" stroke="#fff" opacity=".22" stroke-width="1.5" d="M-3 1Q-18 17-17 54M-3 1Q26 10 31 54"/>
 <path fill="var(--tile2)" d="M-56 52H56V59H-56Z"/>
 <path fill="var(--wall)" d="M-43 86q0-15 10-15t10 15v20h-20Zm53 0q0-15 10-15t10 15v20H10Z"/>
 <path fill="var(--arch)" d="M-41 85a7 8 0 1 1 14 0v19h-14Zm54 0a7 8 0 1 1 14 0v19H13Z"/>
 <path fill="var(--shade)" d="M-44 103h20v4h-20Zm54 0h20v4H10Z"/>
 <path fill="var(--shadow)" d="M-69 133Q-69 113-43 112H56L78 132V216H-69Z"/>
 <path fill="var(--wall)" d="M-69 224V153a48 48 0 0 1 96 0v71Z"/>
 <path fill="var(--tile)" d="M-42 224v-57a21 24 0 0 1 42 0v57Z"/>
 <path fill="var(--tile2)" d="M-42 224v-57a21 24 0 0 1 21-24v81Z"/>
 <path fill="var(--arch)" d="M42 146h18v33H42Z"/>
 <path fill="none" stroke="var(--shade)" stroke-width="2.7" d="M-48 200v-35a27 28 0 0 1 54 0v35"/>
 <circle r="5.5" cx="-21" cy="124" fill="var(--arch)"/>
 <circle r="2" cx="-15" cy="183" fill="var(--cream)"/>
</g>
<g id="cottages">
 <path fill="var(--wall)" d="M-8 12H3V0h13v12h48v90H-8Z"/>
 <path fill="var(--shadow)" d="M64 12 103 27V99H64Z"/>
 <path fill="var(--shade)" d="M-8 12H64V15H-8ZM-3-3H19V1H-3Z"/>
 <path fill="var(--tile)" d="M1 30h14v22H1Zm31 0h16v33H32Z"/>
 <path fill="var(--arch)" d="M5 30h7v22H5Zm69 6 13 5v21l-13-5Z"/>
 <path fill="var(--wall)" d="M25 67H94V157H25Z"/>
 <path fill="var(--shadow)" d="m25 67-55 17v71h55Z"/>
 <path fill="var(--tile)" d="M37 85H50V104H37ZM68 85h14v32H68Z"/>
 <path fill="var(--shade)" d="M21 65H97V70H21ZM-30 84l51-19v5l-51 17Z"/>
 <path fill="var(--arch)" d="M-6 95l12-4v19l-12 4Z"/>
</g>
<g id="bloom">
 <path fill="var(--leaf)" d="M0 6Q-30 4-28-14-10-14 0 6M0 7Q11-13 30-7 24 8 0 7"/>
 <path fill="var(--petal)" d="M-2 12Q-28 1-18-8-12-14-1-8Q3-24 13-18 20-13 13-4 23-5 24 2 22 17-2 12"/>
 <path fill="var(--flower)" d="M-15-2Q-22-21-9-19-3-18 1-12 9-22 14-13 18-4 2 1-3 10-16 7-15-2Z"/>
 <circle r="3" cx="4" cy="-4" fill="var(--cream)"/>
</g>
<g id="bouquet">
 <path fill="var(--leaf)" d="M-23 13Q-21-26 1-48L20-75Q22-53 40-51L64-41Q105-41 111-15L139-9Q110 3 97 25L71 24Q52 19 41 36H-23Z"/>
 <path fill="none" stroke="var(--leaf)" stroke-width="6" stroke-linecap="round" d="M41 69Q48-18 109-60M49 73Q20-46-19-82M43 40Q67-8 135-5"/>
 <path fill="var(--leaf)" d="M85-39Q79-54 96-76 101-57 85-39M110-58Q128-78 147-77 135-58 110-58M100-51Q125-52 134-37 113-35 100-51M108-3Q118 20 154 18 143-2 108-3M28-36Q21-63 40-93 54-66 28-36M60-21Q47-45 63-66 74-42 60-21M17 0Q41 6 40 33 14 17 17 0"/>
 <use href="#bloom" transform="translate(0 -61) rotate(30) scale(1.3)"/><use href="#bloom" transform="translate(46 -53) scale(.75)"/>
 <use href="#bloom" transform="translate(104 -57) rotate(-23) scale(.7)"/><use href="#bloom" transform="translate(79 -26) scale(1.05)"/>
 <use href="#bloom" transform="translate(24 -24) rotate(27) scale(1.15)"/><use href="#bloom" transform="translate(48 -12) rotate(-24)"/>
 <use href="#bloom" transform="translate(105 -9) rotate(39) scale(.9)"/><use href="#bloom" transform="translate(140 -7) rotate(-12) scale(.58)"/>
 <use href="#bloom" transform="translate(7 5) rotate(-12) scale(.92)"/><use href="#bloom" transform="translate(76 13) rotate(17) scale(.6)"/>
 <path fill="var(--pot)" d="M3 41H89V54H3ZM9 56H83L72 120H22Z"/>
 <path fill="var(--petal)" opacity=".55" d="M55 56H83L72 120H39Z"/>
 <path stroke="var(--cream)" stroke-width="4" d="M13 68H80"/>
</g>
<g id="stairs">
 <path fill="var(--wall)" d="M-3 107 123 31 196 31 211 12 266 12 292-3H372V177H-3Z"/>
 <path fill="var(--shadow)" d="M-1 104 118 46H192L122 67H219L72 98 147 115 56 160H0Z"/>
 <path fill="var(--shade)" d="M208 47H372V160H91Z"/>
 <path fill="var(--wall)" d="M188 39H268V50H188ZM165 59H273V73H165ZM139 83H278V98H139ZM107 111H282V128H107ZM72 144H290V166H72Z"/>
 <path fill="var(--shadow)" d="M188 50H268L254 59H165ZM165 73H273L258 83H139ZM139 98H278L265 111H107ZM107 128H282L258 144H72Z"/>
 <path fill="var(--shadow)" d="M228 36 340-17H375V177H236Z"/>
 <path fill="var(--wall)" d="M236 40 347-3V177H274V80Z"/>
 <path fill="var(--tile3)" d="M222 32 341-19 357-13 238 41 222 40Z"/>
 <path fill="var(--tile2)" d="M238 41 357-13V1L238 49Z"/>
</g>
</defs>`;
const tall = `  <svg class="land tall" viewBox="0 0 340 455" preserveAspectRatio="xMidYMid slice" width="100%" height="100%">${defs}
    <rect fill="url(#sky)" width="340" height="206"/>
    <use class="stars" href="#starscape" transform="translate(-8 15) scale(1.15)"/>
    <use href="#sunset" x="96" y="115"/>
    <use class="birds" href="#gulls" x="154" y="85"/>
    <use href="#bay" y="200"/><use href="#lighttrail" x="99" y="200"/>
    <use href="#sail" transform="translate(74 276) scale(.93)"/>
    <use href="#chapel" x="254" y="146"/>
    <use href="#cottages" transform="translate(130 257) scale(.77)"/>
    <use href="#stairs" y="306"/>
    <use href="#bouquet" transform="translate(-6 352) scale(1.12)"/>
    <use href="#bouquet" transform="translate(363 334) scale(-.58 .56)"/>
  </svg>
`;
const wide = `  <svg class="land wide" viewBox="0 0 520 230" preserveAspectRatio="xMidYMid slice" width="100%" height="100%">${defs}
    <rect fill="url(#sky)" width="520" height="115"/>
    <use class="stars" href="#starscape"/>
    <use href="#sunset" transform="translate(232 48) scale(.84)"/>
    <use class="birds" href="#gulls" x="288" y="41"/>
    <use href="#bay" y="110"/><use href="#lighttrail" x="225" y="110"/>
    <use href="#sail" transform="translate(176 180) scale(.89)"/>
    <use href="#chapel" transform="translate(415 54) scale(.88)"/>
    <use href="#cottages" transform="translate(291 140) scale(.82)"/>
    <use href="#stairs" transform="translate(164 191) scale(1.08 .82)"/>
    <path d="M-1 178 165 228 219 218 250 231H-1Z" fill="var(--wall)"/>
    <use href="#bouquet" transform="translate(-5 195) scale(1.06)"/>
    <use href="#bouquet" transform="translate(545 203) scale(-.67 .69)"/>
  </svg>
`;
export function Coast({ dark, desktop }: { dark: boolean; desktop: boolean }) {
  const xml = (desktop ? tall : wide)
    .replace(/var\(--(\w+).*?\)/g, (_, key) => (dark ? night : day)[key])
    .replace(dark ? 'class="birds"' : 'class="stars"', 'opacity="0"');
  return <SvgXml xml={xml} width="100%" height="100%" />;
}
