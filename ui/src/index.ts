// The bundle's entry: the Filament page and the line on each printer's card.
import { defineModule } from "@prusa/connect-ui/slots";

import { FilamentLine } from "./filament-line";
import { FilamentPage } from "./filament-page";
import { holdHost } from "./host";
import { SpoolsPage } from "./spools-page";
import "./styles.css";

export default defineModule((host) => {
  holdHost(host);
  host.register.page("filament", FilamentPage);
  host.register.page("spools", SpoolsPage);
  host.register.deviceCard("filament", FilamentLine);
});
