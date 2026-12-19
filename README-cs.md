# FaceSearch

FaceSearch je lokální (self-hosted) offline aplikace pro vyhledávání podobných obličejů na policejních pracovních stanicích. Pomáhá policistům a specialistům rychle vyhledat vizuálně podobné obličeje ve velkých lokálních kolekcích obrázků (například v obrázcích získaných z forenzní bitové kopie zajištěného zařízení).

Systém běží lokálně v Dockeru. **Nepřipojuje se** k online databázím obličejů, sociálním sítím ani cloudovým AI službám. Všechny obrázky, detekce obličejů, embeddingy i auditní záznamy zůstávají ve vašem lokálním prostředí.

> **Důležité:** FaceSearch je podpůrný nástroj pro vyšetřování. Nalezené shody jsou pouze kandidáti podle podobnosti a musí je vždy zkontrolovat a potvrdit oprávněný policista/specialista. Nástroj nesmí být jediným podkladem pro nepříznivé právní rozhodnutí.

---

## Pro koho je aplikace určena

- Policejní vyšetřovatelé a specialisté digitální forenzní analýzy pracující s velkým množstvím lokálních obrázků.
- Týmy, které potřebují rychle zúžit miliony souborů na zvládnutelnou množinu kandidátních obrázků s konkrétní osobou.

## Typické případy použití

### 1) Identifikace oběti / CSAM (typický forenzní scénář)
Policista má aktuální referenční fotografii oběti (nebo jiný zákonně získaný referenční snímek) a velký lokální dataset ze zajištěného zařízení / bitové kopie. FaceSearch umí:

1. Zaindexovat obličeje nalezené v zajištěné sadě obrázků.
2. Porovnat referenční obličej s naindexovanými obličeji.
3. Vrátit nejpodobnější kandidáty pro ruční kontrolu.

Tím může výrazně zkrátit čas ručního prověřování, když je potřeba najít snímky stejné osoby ve velmi velké kolekci.

### 2) Hledání osoby v obrázcích ze zajištěného zařízení
Podle známé fotografie osoby vyhledat možné shody v lokálních případech.

### 3) Propojení výskytů osoby v rámci případu
Vybrat detekovaný obličej na jednom snímku a najít podobné obličeje ve stejném případu nebo v jiných případech, ke kterým máte přístup.

### 4) Třídění (triage) velkých forenzních dumpů obrázků
Pomocí detekce/indexace obličejů se zaměřit na obrázky, kde byl obličej skutečně nalezen.

---

## Jak to funguje

1. **Vytvořte případ** (hlavní přehled).
2. **Nahrajte obrázky** (přetažení myší, výběr souborů, výběr složky nebo ZIP). Soubory se uloží do lokálního datového adresáře případu.
3. **Na pozadí se automaticky spustí indexace**:
   - obrázek se načte/dekóduje
   - detekují se obličeje (SCRFD/InsightFace)
   - obličej se zarovná/ořízne
   - vypočítá se embedding obličeje (vektorová reprezentace ve stylu ArcFace)
   - embedding se uloží do PostgreSQL/pgvector
4. **Vyhledávání** probíhá výběrem již detekovaného obličeje nebo nahráním referenčního (probe) obrázku.
5. **Kontrola výsledků** (skóre podobnosti), označení relevantních shod a export označených obrázků.

Zpracování běží ve frontě na pozadí. Stránku můžete zavřít a vrátit se později; průběh je vidět v detailu případu. Indexaci lze zastavit i znovu spustit.

### Komponenty

| Komponenta | Úloha |
|---|---|
| `api` (Go + Gin) | Webové UI, přihlášení, správa případů, fronta uploadu, vyhledávací API |
| `python` (FastAPI + InsightFace/ONNX Runtime) | Detekce/zarovnání/embedding obličejů (`/pipeline`) |
| `db` (PostgreSQL + pgvector) | Uživatelé, případy, obrázky, obličeje, embeddingy, auditní log |

---

## Doporučený postup pro velmi velké datasety (miliony obrázků)

Samotná detekce/embedding obličeje je na jeden obrázek rychlá, ale **čtení, dekódování a přenos milionů souborů už výkonově náročné je**. Pro nejlepší průchodnost a nižší zátěž doporučujeme data před indexací ve FaceSearch předfiltrovat:

1. **Nejprve deduplikace** (přesný hash / perceptual hash), aby se stejná práce nedělala opakovaně.
2. **Předběžné odfiltrování zjevných nerelevantních souborů**:
   - odstranit ikony/miniatury/malé obrázky (např. méně než ~10 000 px, nebo velmi malé rozměry jako < 80×80; práh zvolte podle případu)
   - přeskočit nepodporované/poškozené soubory
   - případně přeskočit screenshoty/UI assety podle cest/typů, pokud to dává smysl
3. **Prefiltr „obsahuje osobu“ (volitelné, ale užitečné při velkém objemu):** spustit rychlou CNN klasifikaci nebo lehký detektor, který ponechá jen obrázky pravděpodobně obsahující osoby/obličeje. To může výrazně snížit I/O i objem indexace.
4. **Do FaceSearch nahrát jen pozitivní podmnožinu** pro detekci obličejů + embedding + vyhledávání podobnosti.
5. **Spustit FaceSearch na zúžené sadě** a výsledky ručně prověřit.

### Jaká je optimální pipeline?

Neexistuje jedna nejlepší pipeline pro všechny případy; záleží na kvalitě dat a hardwaru. Praktický výchozí postup:

- **Malá/střední sada (tisíce až nízké stovky tisíc):** rovnou indexace ve FaceSearch (aplikace už sama přeskakuje nepodporované soubory a zpracovává frontu ve workerech).
- **Velká sada (stovky tisíc až miliony):** deduplikace + filtr velikosti/ikon + rychlý prefiltr osob + indexace obličejů ve FaceSearch.
- **Velmi „špinavý“ dump (cache, ikony, UI balíčky):** agresivní předfiltr nejdřív (typ souboru, velikost, pravidla cest, detektor osob) obvykle ušetří nejvíc celkového času.

Praktické pravidlo: nejdřív nejlevnější filtr (metadata/velikost/hash), potom středně náročný (jednoduchá CNN/klasifikátor osob), a až nakonec nejspecifičtější krok (detekce obličeje/embedding a vyhledávání podobnosti).

---

## Instalace (Docker, CPU)

### Předpoklady
- Docker + Docker Compose
- Git LFS (nutné pro stažení modelů)
- Dostatek místa na disku pro obrázky a databázi

### 1) Stažení repozitáře (včetně LFS)

```bash
git lfs install
git clone git@github.com:JanRoslein/face_search.git
cd face_search
git lfs pull
```

Pokud soubory v `models/buffalo_l/` vypadají jako malé textové pointery, spusťte `git lfs pull`.

### 2) Konfigurace prostředí

```bash
cp .env.example .env
```

Nastavte minimálně:
- `FS_DB_PASSWORD`
- `FS_ADMIN_USERNAME` (6 číslic)
- `FS_ADMIN_PASSWORD`

### 3) Spuštění

```bash
docker compose up --build -d
```

Otevřete: http://localhost:8080

### 4) Přihlášení
Použijte administrátorské údaje z `.env`.

---

## Modely

Python služba načítá ONNX modely z `models/buffalo_l/`:
- `det_10g.onnx` (detektor obličejů)
- `w600k_r50.onnx` (model embeddingu obličeje)

V tomto repozitáři jsou uloženy přes Git LFS.

---

## Bezpečnostní a provozní poznámky

- Aplikace je navržena pro **lokální/offline** použití; bez zpevnění ji nevystavujte na internet.
- Změňte výchozí/admin hesla a používejte silná hesla.
- Udržujte aktualizovaný hostitelský systém, Docker image i OS.
- Aplikace ukládá lokálně biometricky odvozená data (embeddingy obličejů) i snímky případů; úložiště chraňte šifrováním disku a řízením přístupu podle pravidel vaší organizace.
- Pravidelně kontrolujte auditní logy a přístupy uživatelů.
- Sdílení případů používejte jen v nezbytném rozsahu.

---

## AI Act EU / právní soulad (informativně, nejde o právní poradenství)

Tato část je technická orientace pro policisty a správce. **Nejde o právní poradenství.** Vždy se obraťte na právní oddělení / pověřence pro ochranu osobních údajů ve vaší organizaci.

### Relevantní body AI Act (EU)

- **Biometrická identifikace na dálku v reálném čase ve veřejně přístupných prostorách pro účely vymáhání práva** je v zásadě zakázaná podle čl. 5(1)(h), s úzkými, přísně regulovanými výjimkami (např. cílené hledání obětí, bezprostřední hrozba, některé závažné trestné činy) a s národní autorizací/zárukami.
- **Systémy biometrické identifikace na dálku pořízené „post“ / retrospektivně** (ne real-time skenování veřejného prostoru) jsou obecně považovány za **vysoce rizikové AI** podle přílohy III (biometrie, bod 1(a)), pokud je jejich použití zákonné.
- **Biometrická kategorizace** odvozující citlivé atributy je zakázaná (čl. 5(1)(g), s úzkými výjimkami).
- U vysoce rizikových AI systémů platí povinnosti jako řízení rizik, governance dat, dokumentace/logování, transparentnost, lidský dohled, přesnost/robustnost/kybernetická bezpečnost a podle role i konformita/registrace.

### Jak je FaceSearch navržen (a kde může vzniknout kolize/riziko)

FaceSearch v této podobě:

- pracuje **offline/lokálně** (žádné online zdroje, žádné hledání v internetových databázích obličejů),
- indexuje **lokální obrázky dodané policistou** (např. extrakty z forenzní bitové kopie),
- provádí detekci obličejů + embedding + vyhledávání podobnosti (schopnost biometrické identifikace / porovnání obličejů),
- je určen pro **investigativní tipy s lidskou kontrolou**, ne pro autonomní rozhodování.

Možné body souladu/kolize:

- **Pokud je používán policií/pro účely vymáhání práva jako systém biometrické identifikace (včetně retrospektivního hledání v případech), může spadat do kategorie vysoce rizikové AI** (příloha III, biometrie). To automaticky neznamená „nelegální“, ale znamená to povinnosti režimu high-risk AI a požadavky zákonného důvodu/procesních záruk.
- **Nesmí být používán pro zakázanou biometrickou identifikaci na dálku v reálném čase ve veřejně přístupných prostorách** (živé skenování veřejných kamer) mimo přísný zákonný rámec.
- **Nesmí být používán pro zakázanou biometrickou kategorizaci** (např. odvozování citlivých atributů).
- **Stále platí GDPR / národní právní úprava** (biometrická data jsou v mnoha kontextech zvláštní kategorií osobních údajů). Je nutný právní základ, nezbytnost/přiměřenost, řízení přístupu, limity uchování a procesní záruky.
- **Lidský dohled je v praxi povinný:** kandidáty musí ověřit člověk; žádný nepříznivý krok nesmí být učiněn pouze na základě automatického skóre shody.

### Doporučená praktická opatření

- Používat pouze pro zákonné, autorizované případy a zdroje dat.
- Omezit přístup (účty, role, sdílení případů, přístup k hostiteli).
- Zapnout a kontrolovat auditní logy.
- Zdokumentovat účel, zdroj dat, retenční dobu a provozní postup.
- Ověřit přesnost na reprezentativních datech (falešné pozitivy i falešné negativy se stávají).
- Zaznamenávat lidské rozhodnutí (kdo prověřil, co bylo potvrzeno).

---

## Omezení

- Detekce obličejů může selhat (rozmazání, úhel, zakrytí, nízké rozlišení, masky).
- Skóre podobnosti není důkaz identity.
- Nízká kvalita nebo velmi malé obrázky snižují přesnost.
- Prahy předzpracování (např. minimální počet pixelů) je nutné volit podle případu, aby nedošlo k vyřazení relevantních důkazů.

## Licence / odpovědné použití

- **Kód (tento repozitář, kromě vah modelů):** licencován pod [Apache License 2.0](LICENSE).
- **Váhy modelů (`models/buffalo_l/*.onnx`):** jde o third-party předtrénované váhy InsightFace `buffalo_l`, které jsou poskytovány pouze pro **nekomerční výzkumné účely** (nevztahuje se na ně licence Apache-2.0 pro kód). Viz [`models/buffalo_l/MODEL-LICENSE.txt`](models/buffalo_l/MODEL-LICENSE.txt) a [`NOTICE`](NOTICE).

**Upozornění pro komerční použití:** dodávané váhy modelů nejsou licencovány pro komerční použití. Pro komerční použití tohoto projektu je nutné **natrénovat vlastní model** (nebo použít jiné vhodně licencované náhradní váhy kompatibilní s touto pipeline) a zajistit potřebná práva/licence k takovému modelu; licence Apache-2.0 se vztahuje pouze na kód, nikoli na third-party váhy InsightFace.

Používejte pouze v souladu s platným právem, interní autorizací a forenzními postupy.
