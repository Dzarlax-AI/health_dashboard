import { fireEvent, render, screen, within } from "@testing-library/react";
import * as api from "../../api/client";
import { SleepPage } from "../sleep/SleepPage";
import { MetricPanels } from "./MetricPanels";
import { panelScreen, type PanelScreen } from "./scoreData";
import { ScoreRoute } from "./ScoreScreen";

const date = "2031-03-11";
const view: PanelScreen["panels"][number] = {
  key:"cardio", date, lang:"en", rule_version:"v1", status:"calculated", title:"Recent measurements",
  value:{text:""},
  blocks:[{type:"summary",text:"Within your usual range."},
    {type:"facts",level:2,items:[{label:"Resting heart rate",text:"62 bpm",detail:"11 March · 55–65 bpm"}]}],
};
const base: PanelScreen = {
  catalog:9, enabled:true, key:"section", params:{section:"cardio"}, lang:"en", title:"Cardio",
  date, blocks:[], panels:[view],
};

afterEach(() => {vi.restoreAllMocks();});

it("shows dated personal ranges and opens the full detail from the same request", async () => {
  const get = vi.spyOn(api,"getScreen").mockResolvedValue(base);
  const load = vi.spyOn(api,"getExplanation").mockResolvedValue(view);
  const {container} = render(<ScoreRoute domain="cardio" locale="en">
    {(_, panels) => panels ? <MetricPanels data={panels} locale="en"/> : "Fallback"}
  </ScoreRoute>);
  expect(await screen.findByText("11 March · 55–65 bpm")).toBeVisible();
  expect(get).toHaveBeenCalledWith({path:{key:"section"},query:{lang:"en",days:30,catalog:9,section:"cardio"}},expect.any(AbortSignal));
  fireEvent.click(container.querySelector(".explanation__toggle--compact")!);
  const modal=within(await screen.findByRole("dialog"));
  expect(await modal.findByText("Within your usual range.")).toBeVisible();
  expect(load).not.toHaveBeenCalled();
});

it("rejects older catalogs, wrong sections, locales, ambiguous panels and mismatched nights", () => {
  expect(panelScreen({...base,catalog:8},"cardio","en")).toBeUndefined();
  expect(panelScreen(base,"activity","en")).toBeUndefined();
  expect(panelScreen(base,"cardio","ru")).toBeUndefined();
  expect(panelScreen({...base,panels:[view,view]},"cardio","en")).toBeUndefined();
  const duration={...view,key:"sleep_duration",value:{text:"7 h"}};
  const sleep={...base,key:"sleep",hero:{id:"sleep.hero",type:"ring",as_of:date},
    panels:[duration,{...duration,key:"sleep_score",date:"2031-03-10"},{...duration,key:"unreleased"}]};
  expect(panelScreen(sleep,"sleep","en")?.panels).toEqual([duration]);
});

it("keeps the activity interpretation with its step count", () => {
  const activity={...base,params:{section:"activity"},blocks:[{
    type:"value_cards",id:"section.kpis",value_cards:{items:[
      {title:"Steps",value_text:"5800"},{title:"Exercise",value_text:"21 min",subtitle:"Goal: 30 minutes"},
      {title:"Active energy",value_text:"240 kcal"},
    ]},
  }],panels:[{...view,key:"activity",value:{text:"5800"},
    blocks:[{type:"summary",text:"Your usual count by noon is 4000."},{type:"text",level:2 as const,text:"Above usual."}]}]};
  render(<MetricPanels locale="en" data={panelScreen(activity,"activity","en")!}/>);
  expect(screen.getByText("5800")).toBeVisible();
  expect(screen.getByText("21 min")).toBeVisible();
  expect(screen.getByText("Goal: 30 minutes")).toBeVisible();
  expect(screen.getByText("240 kcal")).toBeVisible();
  expect(screen.getByText("Above usual.")).toBeVisible();
});

it("shows the server night card under the sleep panels", () => {
  vi.spyOn(globalThis,"fetch").mockImplementation(() => new Promise(() => {}));
  const sleep: PanelScreen = {...base,key:"sleep",title:"Sleep",labels:{preliminary:"preliminary"},
    panels:[{...view,key:"sleep_duration",value:{text:"7 h"}}],
    blocks:[{id:"sleep.night",type:"list",title:"Night",state:"preliminary",list:{rows:[
      {title:"Recovery",value_text:"72 of 100",as_of:date},
      {title:"HRV in sleep",value_text:"45 ms",subtitle:"To recovery: +5.0",as_of:date}]}}]};
  const {unmount} = render(<SleepPage panels={sleep}/>);
  const night = within(screen.getByRole("region",{name:"Night"}));
  expect(night.getByText("72 of 100")).toBeVisible();
  expect(night.getByText("To recovery: +5.0")).toBeVisible();
  expect(night.getByText("preliminary")).toBeVisible();
  unmount();
  render(<SleepPage panels={{...sleep,blocks:[]}}/>);
  expect(screen.queryByRole("region",{name:"Night"})).toBeNull();
});
