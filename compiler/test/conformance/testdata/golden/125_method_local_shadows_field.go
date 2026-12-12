package main

import std "yz/runtime/rt"

type _fooBar struct {
	std.Cown
	_outer *Foo
	tag std.String
}

func New_fooBar(_outer *Foo, tag std.String) *_fooBar {
	return &_fooBar{
		_outer: _outer,
		tag: tag,
	}
}

func (self *_fooBar) String() string {
	return "_fooBar(_outer: " + std.StringifyRepr(self._outer) + ", tag: " + std.StringifyRepr(self.tag) + ")"
}

func (self *_fooBar) withParam(name std.String) std.String {
	name = name.Plus(std.NewString("!"))
	return name.Plus(std.NewString("/")).Plus(self.tag)
}

func (self *_fooBar) WithParam(name std.String) std.String {
	return std.LazyString(std.Schedule(&self.Cown, func() std.String {
		return self.withParam(name)
	}))
}

func (self *_fooBar) withLocal() std.String {
	var first std.String = self._outer.city
	var city std.String = std.NewString("local")
	city = std.NewString("q")
	return first.Plus(std.NewString("/")).Plus(city)
}

func (self *_fooBar) WithLocal() std.String {
	return std.LazyString(std.Schedule(&self.Cown, func() std.String {
		return self.withLocal()
	}))
}

type Foo struct {
	std.Cown
	name std.String
	city std.String
}

func NewFoo(name std.String, city std.String) *Foo {
	return &Foo{
		name: name,
		city: city,
	}
}

func (self *Foo) String() string {
	return "Foo(name: " + std.StringifyRepr(self.name) + ", city: " + std.StringifyRepr(self.city) + ")"
}

func (self *Foo) Name() std.String {
	return self.name
}

func (self *Foo) City() std.String {
	return self.city
}

type Baz struct {
	std.Cown
	name std.String
}

func NewBaz(name std.String) *Baz {
	return &Baz{
		name: name,
	}
}

func (self *Baz) String() string {
	return "Baz(name: " + std.StringifyRepr(self.name) + ")"
}

func (self *Baz) greet(name std.String) std.String {
	return name
}

func (self *Baz) Greet(name std.String) std.String {
	return std.LazyString(std.Schedule(&self.Cown, func() std.String {
		return self.greet(name)
	}))
}

func (self *Baz) Name() std.String {
	return self.name
}

type _mainBoc struct {
	std.Cown
}

func (self *_mainBoc) String() string {
	return "{ " + "call: {}" + " }"
}

func (self *_mainBoc) call() std.Unit {
	var f *Foo = NewFoo(std.NewString("a"), std.NewString("c"))
	var b *_fooBar = New_fooBar(f, std.NewString("t"))
	std.Print(b.WithParam(std.NewString("p")))
	std.Print(b.WithLocal())
	std.Print(f.name)
	std.Print(f.city)
	var z *Baz = NewBaz(std.NewString("field"))
	std.Print(z.Greet(std.NewString("arg")))
	std.Print(z.name)
	return std.TheUnit
}

func (self *_mainBoc) Call() std.Unit {
	return std.LazyUnit(std.Schedule(&self.Cown, func() std.Unit {
		return self.call()
	}))
}

var Main = &_mainBoc{}

func main() {
	Main.Call().Force()
}
